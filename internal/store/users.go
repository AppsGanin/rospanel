package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/AppsGanin/rospanel/internal/model"
)

const userCols = `id, name, uuid, password, sub_token, enabled,
	data_limit, expire_at, used_up, used_down, last_up, last_down, created_at,
	reset_period, last_reset_at, last_seen, device_limit, speed_limit, speed_override, tg_chat_id,
	plan_id, trial_used, tg_link_code, tg_link_code_at, notified_status,
	notified_expire_at, notified_quota_at, device_over_since, note, tags, wg_private_key,
	abuse_action, abuse_until, abuse_prev_speed, abuse_warned_day, hold_seconds, awg_slot,
	extra_devices, pack_data, hook_expire_at, hook_quota_at, hook_expire_stage, mailing_off, lang, hwid_limit`

// Lookups by a column whose index is partial. SQLite uses a partial index only when
// the query's own WHERE implies the index's, and to the planner "sub_token = ?" does
// not imply that sub_token is non-empty: the bound value could be the excluded one.
// So each of these repeats the index condition. Without it every subscription fetch
// and every message to the bot read the whole users table: with 50,000 users and 14
// subscription fetches a second the panel took 74% of a 1-vCPU core, and 54% with
// the index. TestUserLookupsUseTheirIndexes holds them to it.
const (
	userBySubTokenSQL       = `SELECT ` + userCols + ` FROM users WHERE sub_token = ? AND sub_token <> '' LIMIT 1`
	userByTelegramChatSQL   = `SELECT ` + userCols + ` FROM users WHERE tg_chat_id = ? AND tg_chat_id <> 0 LIMIT 1`
	detachTelegramChatSQL   = `UPDATE users SET tg_chat_id = 0 WHERE tg_chat_id = ? AND tg_chat_id <> 0`
	dropPrevTelegramChatSQL = `UPDATE users SET tg_prev_chat_id = 0 WHERE tg_prev_chat_id = ? AND tg_prev_chat_id <> 0`
	// The id order comes from the index as well: its entries carry the rowid, so equal
	// keys are already in id order and no sort is needed.
	detachedUserByPrevChatSQL = `SELECT ` + userCols + ` FROM users
		 WHERE tg_prev_chat_id = ? AND tg_prev_chat_id <> 0 AND tg_chat_id = 0
		 ORDER BY id DESC LIMIT 1`
)

// errTagsInvalid is returned by SetUserTags for a list model.NormalizeTags refuses.
// Callers validate before writing, so reaching this means a bug, not user input.
var errTagsInvalid = errors.New("store: invalid user tags")

// CreateUser inserts a user with one credential set (UUID for VLESS, password
// for Trojan + Hysteria2), a subscription token, and optional quota/expiry.
func (s *Store) CreateUser(name, uuid, password, subToken string, dataLimit, expireAt int64, deviceLimit int) (*model.User, error) {
	return s.createUser(name, uuid, password, subToken, dataLimit, expireAt, 0, deviceLimit)
}

// CreateUserOnHold inserts a user whose term starts on their first connection:
// no expiry date yet, holdSeconds long once it starts. One statement, so a user
// that should be on hold never exists for a moment without an end.
func (s *Store) CreateUserOnHold(name, uuid, password, subToken string, dataLimit, holdSeconds int64) (*model.User, error) {
	return s.createUser(name, uuid, password, subToken, dataLimit, 0, holdSeconds, 0)
}

func (s *Store) createUser(name, uuid, password, subToken string, dataLimit, expireAt, holdSeconds int64, deviceLimit int) (*model.User, error) {
	var id int64
	err := s.db.QueryRow(
		`INSERT INTO users (name, uuid, password, sub_token, data_limit, expire_at, hold_seconds, device_limit, hwid_limit)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		name, uuid, encField(password), subToken, dataLimit, expireAt, holdSeconds, deviceLimit, deviceLimit,
	).Scan(&id)
	if err != nil {
		return nil, err
	}
	users, err := s.queryUsers(`SELECT `+userCols+` FROM users WHERE id = ?`, id)
	if err != nil || len(users) == 0 {
		return nil, err
	}
	return &users[0], nil
}

// ImportedUser is everything an importer knows about a user coming from another
// panel: the credentials to keep, the limits and the usage so far.
type ImportedUser struct {
	Name        string
	UUID        string
	Password    string
	SubToken    string
	DataLimit   int64
	ExpireAt    int64
	HoldSeconds int64 // a term starting on the first connection; ignored with an ExpireAt
	UsedUp      int64
	UsedDown    int64
	DeviceLimit int
	HWIDLimit   int
	SpeedLimit  int
	ResetPeriod string
	Enabled     bool
	Note        string
	Tags        []string // already in model.NormalizeTags form
	// WGPrivateKey carries the user's AmneziaWG identity over, so the configs they
	// already hold keep working. Empty mints one on first use, as for a new user.
	WGPrivateKey string
}

// ImportUser inserts a user with the credentials and counters another panel had
// for them, in one statement, so a half-imported user cannot exist. The UUID
// column is UNIQUE: an id already present fails the insert, which is how a second
// import of the same file is kept from doubling everyone.
func (s *Store) ImportUser(in ImportedUser) (*model.User, error) {
	enabled := 0
	if in.Enabled {
		enabled = 1
	}
	var id int64
	period := in.ResetPeriod
	if period == "" {
		period = "none"
	}
	// A rolling period needs an anchor to roll from. Every other way a period is set
	// stamps one; an import did not, and resetDue reads an anchor of 0 as "never
	// reset" and answers "not due" forever — so a user brought over from another panel
	// with a monthly quota kept whatever usage they arrived with and never refilled.
	// The cycle starts at the import, which is the only moment this panel knows about.
	err := s.db.QueryRow(
		`INSERT INTO users (name, uuid, password, sub_token, enabled, data_limit, expire_at, hold_seconds,
		   used_up, used_down, device_limit, speed_limit, speed_override, reset_period, last_reset_at, note, tags, wg_private_key,
		   hwid_limit)
		 VALUES (?, ?, ?, ?, ?, ?, ?, CASE WHEN ? > 0 THEN 0 ELSE ? END, ?, ?, ?, ?, ?, ?,
		   CASE WHEN ? = 'none' THEN 0 ELSE unixepoch() END,
		   ?, ?, ?, ?) RETURNING id`,
		in.Name, in.UUID, encField(in.Password), in.SubToken, enabled, in.DataLimit, in.ExpireAt,
		in.ExpireAt, max(in.HoldSeconds, 0),
		in.UsedUp, in.UsedDown, in.DeviceLimit, in.SpeedLimit, in.SpeedLimit, period, period, in.Note,
		model.EncodeTags(in.Tags), encField(in.WGPrivateKey), in.HWIDLimit,
	).Scan(&id)
	if err != nil {
		return nil, err
	}
	return s.GetUser(id)
}

// UserUUIDs returns every UUID in use, for an importer to tell "already here"
// from "new" before it writes anything.
func (s *Store) UserUUIDs() (map[string]int64, error) {
	rows, err := s.db.Query(`SELECT id, uuid FROM users`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var id int64
		var u string
		if err := rows.Scan(&id, &u); err != nil {
			return nil, err
		}
		out[strings.ToLower(u)] = id
	}
	return out, rows.Err()
}

// SubTokens returns every subscription token in use. The column is uniquely
// indexed, so an importer carrying tokens from another panel has to know which
// ones are taken before it writes — a collision is an insert error, and the user
// it would fail is one nobody could then reach.
func (s *Store) SubTokens() (map[string]struct{}, error) {
	rows, err := s.db.Query(`SELECT sub_token FROM users WHERE sub_token != ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]struct{}{}
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		out[t] = struct{}{}
	}
	return out, rows.Err()
}

// ListUsers returns all users, newest first.
func (s *Store) ListUsers() ([]model.User, error) {
	return s.queryUsers(`SELECT ` + userCols + ` FROM users ORDER BY id DESC`)
}

// UserStatesByID returns the given users, newest first, carrying what the traffic
// accounting and the enforcement pass read — and nothing else:
//
//	ID, Name, Enabled, PlanID, DataLimit, ExpireAt, HoldSeconds,
//	UsedUp, UsedDown, LastUp, LastDown, ResetPeriod, LastResetAt,
//	DeviceLimit, DeviceOverSince, TgChatID,
//	NotifiedStatus, NotifiedExpireAt, NotifiedQuotaAt, HookExpireAt, HookQuotaAt, HookExpireStage,
//	ActiveDevices and Status (derived as ListUsers derives them).
//
// Credentials, keys, notes, tags and bot codes are left zero.
// TestUserStatesServeEnforcementAsWholeUsers holds the consumers to these fields.
func (s *Store) UserStatesByID(ids []int64) ([]model.User, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	b, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	return s.userStates(`SELECT `+userStateCols+` FROM users
		WHERE id IN (SELECT value FROM json_each(?)) ORDER BY id DESC`, len(ids) <= userStatesByKeyMax, string(b))
}

// userStatesByKeyMax is how many users' devices are counted from their own rows; for
// more, one grouped pass over the window of everyone online is cheaper.
const userStatesByKeyMax = 1000

const userStateCols = `id, name, enabled, plan_id, data_limit, expire_at, hold_seconds,
	used_up, used_down, last_up, last_down, reset_period, last_reset_at,
	device_limit, device_over_since, tg_chat_id,
	notified_status, notified_expire_at, notified_quota_at, hook_expire_at, hook_quota_at, hook_expire_stage`

// userStates reads user states. byKey counts the devices of the users read from their
// own rows rather than from the window of everyone online.
func (s *Store) userStates(query string, byKey bool, args ...any) ([]model.User, error) {
	countIP, ipDefault := s.ipRules() // one row of settings, from the read pool
	now := s.nowUnix()
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.User
	for rows.Next() {
		var u model.User
		var enabled int
		if err := rows.Scan(&u.ID, &u.Name, &enabled, &u.PlanID, &u.DataLimit, &u.ExpireAt, &u.HoldSeconds,
			&u.UsedUp, &u.UsedDown, &u.LastUp, &u.LastDown, &u.ResetPeriod, &u.LastResetAt,
			&u.DeviceLimit, &u.DeviceOverSince, &u.TgChatID,
			&u.NotifiedStatus, &u.NotifiedExpireAt, &u.NotifiedQuotaAt, &u.HookExpireAt, &u.HookQuotaAt, &u.HookExpireStage); err != nil {
			return nil, err
		}
		u.Enabled = enabled != 0
		out = append(out, u)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	since := now - model.DeviceOnlineWindow
	var counts map[int64]int
	if byKey {
		ids := make([]int64, len(out))
		for i := range out {
			ids[i] = out[i].ID
		}
		counts, _ = s.ActiveDeviceCountsOf(ids, since)
	} else {
		counts, _ = s.ActiveDeviceCounts(since)
	}
	for i := range out {
		u := &out[i]
		u.ActiveDevices = counts[u.ID]
		u.IPLimit = model.EffectiveIPLimit(u.DeviceLimit, ipDefault)
		u.Status = userStatus(u.Enabled, u.ExpireAt, u.UsedUp+u.UsedDown, u.DataLimit, now,
			u.ActiveDevices, u.IPLimit, u.DeviceOverSince, countIP)
	}
	return out, nil
}

// candidateMargin widens the time-based candidate conditions by a few seconds: they are
// evaluated a moment before the pass derives the statuses again, and a user whose
// expiry falls into that moment must still be a candidate.
const candidateMargin = 5

// EnforcementCandidates returns the ids of the users the enforcement pass may have
// something to tell about — a superset, never fewer:
//
//   - a status other than the one last notified. Statuses are derived here as Go
//     derives them, except "over the device limit", which needs a count of addresses:
//     every user who can be in that state — stamped past (or nearly past) the grace —
//     is a candidate instead;
//   - an expiry moments away, whose status the pass may see change;
//   - an expiry inside the warning horizon that has not been warned about;
//   - a quota warning due, or one to re-arm;
//   - the same two for the webhook reminders (Reminders.Hook*), whose thresholds are
//     their own — and only while they are on, or everyone in the horizon would be a
//     candidate every pass.
//
// Everyone else the pass would read and skip: their status is the one already
// notified, and neither warning applies. At 50,000 users reading them all was ~200 ms
// on a fast core, every stats poll and every batch of node reports, to find usually
// nobody. Anything that changes after this query and before the pass is seen by the
// next pass, because an unnotified status stays unnotified.
// TestEnforcementCandidatesMissNobody runs the pass both ways over random users.
func (s *Store) EnforcementCandidates(now int64, r Reminders) ([]int64, error) {
	return s.ids(`SELECT id FROM users u
		WHERE notified_status <> CASE
		        WHEN enabled = 0 THEN 'disabled'
		        WHEN expire_at > 0 AND expire_at <= ? THEN 'expired'
		        WHEN data_limit > 0 AND used_up + used_down >= data_limit THEN 'limited'
		        ELSE 'active' END
		   OR (`+ipLimitU+` > 0 AND device_over_since <> 0 AND device_over_since <= ?)
		   OR (expire_at > ? AND expire_at <= ?)
		   OR (tg_chat_id <> 0 AND expire_at > ? AND expire_at <= ? AND notified_expire_at <> expire_at)
		   OR ((data_limit > 0 AND (used_up + used_down) * 100 >= data_limit * ?) <> (notified_quota_at <> 0))
		   OR (? > 0 AND enabled = 1 AND expire_at > ? AND expire_at <= ? AND (hook_expire_at <> expire_at
		       OR hook_expire_stage = 0 OR CASE -- model.HookExpireStages, nearest first
		         WHEN expire_at <= ? THEN 1 WHEN expire_at <= ? THEN 3 WHEN expire_at <= ? THEN 7 ELSE 14
		       END < hook_expire_stage))
		   OR (? > 0 AND (enabled = 1 AND data_limit > 0 AND (used_up + used_down) * 100 >= data_limit * ?) <> (hook_quota_at <> 0))`,
		now,
		now-model.DeviceLimitGrace+candidateMargin,
		now-candidateMargin, now+candidateMargin,
		now-candidateMargin, now+r.Expiring+candidateMargin,
		model.TrafficWarnPercent,
		r.HookExpiring, now-candidateMargin, now+r.HookExpiring+candidateMargin,
		now+86400+candidateMargin, now+3*86400+candidateMargin, now+7*86400+candidateMargin,
		r.HookTrafficPercent, r.HookTrafficPercent)
}

// Reminders are the horizons and thresholds the enforcement pass warns at: the
// Telegram expiry warning's, and the webhook reminders' (0 = off).
type Reminders struct {
	Expiring           int64 // seconds before expiry, the Telegram warning
	HookExpiring       int64 // seconds before expiry, user.expiring
	HookTrafficPercent int   // share of the quota spent, user.traffic_low
}

// ResetCandidates returns the ids of users whose quota may be due a reset: those with
// a period and an anchor, the only ones resetDue can ever answer yes for.
func (s *Store) ResetCandidates() ([]int64, error) {
	return s.ids(`SELECT id FROM users WHERE reset_period NOT IN ('', 'none') AND last_reset_at <> 0`)
}

// TrafficBase is one user's row as the stats poll reads it: the raw Xray counters it
// last recorded, and the quota those counters count against.
type TrafficBase struct {
	Up, Down  int64 // last raw Xray counters
	DataLimit int64 // 0 = unlimited
	Used      int64 // used_up + used_down
}

// TrafficBaselines returns every user's last raw Xray counters and quota, by user id —
// what the stats poll subtracts from, and what the quota watch between polls measures
// against. One pass over the table serves both.
func (s *Store) TrafficBaselines() (map[int64]TrafficBase, error) {
	return s.trafficBases(`SELECT id, last_up, last_down, data_limit, used_up + used_down FROM users`)
}

// QuotaBaselines is TrafficBaselines for the users with quota left alone — what the
// quota watch re-reads after a user edit, without building a row for everyone else.
func (s *Store) QuotaBaselines() (map[int64]TrafficBase, error) {
	return s.trafficBases(`SELECT id, last_up, last_down, data_limit, used_up + used_down FROM users
		WHERE data_limit > 0 AND used_up + used_down < data_limit`)
}

// QuotaLeftOf returns, for those of ids who have a quota with some of it left, how
// many bytes are left. One node sync's worth of users: a bounded lookup, read from the
// pool.
func (s *Store) QuotaLeftOf(ids []int64) (map[int64]int64, error) {
	out := map[int64]int64{}
	if len(ids) == 0 {
		return out, nil
	}
	b, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := s.rdb.Query(`SELECT id, data_limit - used_up - used_down FROM users
		WHERE id IN (SELECT value FROM json_each(?)) AND data_limit > 0 AND used_up + used_down < data_limit`, string(b))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, left int64
		if err := rows.Scan(&id, &left); err != nil {
			return nil, err
		}
		out[id] = left
	}
	return out, rows.Err()
}

func (s *Store) trafficBases(query string) (map[int64]TrafficBase, error) {
	rows, err := s.db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]TrafficBase{}
	for rows.Next() {
		var id int64
		var b TrafficBase
		if err := rows.Scan(&id, &b.Up, &b.Down, &b.DataLimit, &b.Used); err != nil {
			return nil, err
		}
		out[id] = b
	}
	return out, rows.Err()
}

func (s *Store) ids(query string, args ...any) ([]int64, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// UserTunnelKeys returns every user's AmneziaWG private key, by user id, for users
// that have one — what the master's tunnel poll needs to tell its peers apart.
func (s *Store) UserTunnelKeys() (map[int64]string, error) {
	rows, err := s.db.Query(`SELECT id, wg_private_key FROM users WHERE wg_private_key <> ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var key string
		if err := rows.Scan(&id, &key); err != nil {
			return nil, err
		}
		if key = decField(key); key != "" {
			out[id] = key
		}
	}
	return out, rows.Err()
}

// UserSummary is a user as a list of them shows, filters and sorts by: no credentials,
// keys or bot state. The device count is not in it — see ListUserSummaries.
type UserSummary struct {
	ID          int64
	Name        string
	Note        string
	Tags        []string
	Enabled     bool
	DataLimit   int64
	ExpireAt    int64
	HoldSeconds int64
	UsedUp      int64
	UsedDown    int64
	LastSeen    int64
	DeviceLimit int
	IPLimit     int // DeviceLimit resolved against the panel default (0 = none)
	Status      string
}

// ListUserSummaries returns every user as a summary, newest first.
//
// The users page reads the whole table on every request — its filters and chip counts
// are over everyone. Read as whole users that is three dozen columns and two decrypted
// fields per user, copied around as a struct three times this size, plus a count of
// everyone's devices: at 20,000 users on a 1-vCPU box, ~370 ms of CPU a request.
//
// Devices are counted only for the users whose count decides their status — those
// over their limit past the grace — which is usually nobody. A list that shows the
// count asks ActiveDeviceCountsOf for the rows it shows.
func (s *Store) ListUserSummaries() ([]UserSummary, error) {
	return s.userSummaries(`SELECT ` + userSummaryCols + ` FROM users ORDER BY id DESC`)
}

// ListUserSummariesOf is ListUserSummaries for the users given, newest first: what the
// users page reads to bring a few rows of its shared list up to date after an edit,
// rather than all of them. An id with no user is absent from the result.
func (s *Store) ListUserSummariesOf(ids []int64) ([]UserSummary, error) {
	if len(ids) == 0 {
		return []UserSummary{}, nil
	}
	b, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	return s.userSummaries(`SELECT `+userSummaryCols+` FROM users
		WHERE id IN (SELECT value FROM json_each(?)) ORDER BY id DESC`, string(b))
}

const userSummaryCols = `id, name, note, tags, enabled, data_limit, expire_at, hold_seconds,
		used_up, used_down, last_seen, device_limit, device_over_since`

func (s *Store) userSummaries(query string, args ...any) ([]UserSummary, error) {
	// One row of settings, from the read pool.
	countIP, ipDefault := s.ipRules()
	now := s.nowUnix()
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UserSummary
	var over []int64 // device_over_since, per row
	var decides []int64
	for rows.Next() {
		var u UserSummary
		var enabled int
		var tags string
		var overSince int64
		if err := rows.Scan(&u.ID, &u.Name, &u.Note, &tags, &enabled, &u.DataLimit, &u.ExpireAt, &u.HoldSeconds,
			&u.UsedUp, &u.UsedDown, &u.LastSeen, &u.DeviceLimit, &overSince); err != nil {
			return nil, err
		}
		u.Enabled = enabled != 0
		u.Tags = model.DecodeTags(tags)
		u.IPLimit = model.EffectiveIPLimit(u.DeviceLimit, ipDefault)
		out = append(out, u)
		over = append(over, overSince)
		if deviceCountDecides(u.IPLimit, overSince, now, countIP) {
			decides = append(decides, u.ID)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var counts map[int64]int
	if len(decides) > 0 {
		counts, _ = s.ActiveDeviceCountsOf(decides, now-model.DeviceOnlineWindow)
	}
	for i := range out {
		u := &out[i]
		u.Status = userStatus(u.Enabled, u.ExpireAt, u.UsedUp+u.UsedDown, u.DataLimit, now,
			counts[u.ID], u.IPLimit, over[i], countIP)
	}
	return out, nil
}

// ActiveDeviceCountsOf is ActiveDeviceCounts for the given users only: each read from
// the user's own rows, so a handful of users costs a handful of lookups whatever the
// number online.
func (s *Store) ActiveDeviceCountsOf(ids []int64, since int64) (map[int64]int, error) {
	out := make(map[int64]int, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	b, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := s.rdb.Query(activeDeviceCountsOfSQL, string(b), since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// notTunnelIP leaves out the tunnel addresses WireGuard inbounds record (see
// model.TunnelIPLike): a device count is of real addresses.
const notTunnelIP = ` AND ip NOT LIKE '` + model.TunnelIPLike + `'`

const activeDeviceCountsOfSQL = `SELECT user_id, COUNT(DISTINCT ip) FROM connections
	WHERE user_id IN (SELECT value FROM json_each(?)) AND last_seen > ?` + notTunnelIP + `
	GROUP BY user_id`

// UserIDs returns the set of existing user ids.
//
// For callers that only need to know whether an id is real — validating what a node
// reported, say. ListUsers would answer the same question by building every column
// of every row, which is a lot of work to throw away.
func (s *Store) UserIDs() (map[int64]struct{}, error) {
	rows, err := s.db.Query(`SELECT id FROM users`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]struct{})
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = struct{}{}
	}
	return out, rows.Err()
}

// UserCounts is the dashboard's view of the users table: how many there are, how
// many are working, how many are connected right now, and the lifetime traffic
// totals.
type UserCounts struct {
	Total     int
	Active    int
	Online    int
	TotalUp   int64
	TotalDown int64
}

// CountUsers computes UserCounts in one aggregate query.
//
// The dashboard used to get these four numbers by loading every user row into Go
// and folding over the slice — on a 2s stream tick, per connected admin, which also
// meant decrypting every user's stored password (see decField) just to count them.
// This does the same arithmetic in SQLite and returns four scalars, so the cost
// stops scaling with the number of users AND the number of open panel tabs.
//
// The WHERE clause is deriveStatus's "active" case spelled out in SQL, in the same
// order: enabled, not expired, inside the quota, inside the device cap. The two must
// agree — TestCountUsersMatchesDeriveStatus holds them to it.
//
// Online rides on the device-count join that was already there: a user with at
// least one IP seen inside DeviceOnlineWindow is connected right now. Deliberately
// the same window that defines an "active device" everywhere else, so the dashboard
// and a user's device count can never tell different stories about who is on. It
// counts the whole fleet, not just this server — a node's sightings land in the
// same connections table when it syncs.
func (s *Store) CountUsers(now int64) (UserCounts, error) {
	var c UserCounts
	// The device clause is WorkingUsers' clause, term for term, because this number sits
	// next to the user list and any disagreement reads as the panel contradicting itself.
	// It previously omitted both the mode and the grace, so "hwid" and a user inside
	// DeviceLimitGrace each made this count one active user fewer than the list showed.
	err := s.db.QueryRow(`WITH device_count AS (`+deviceCountCTE+`)
		SELECT COUNT(*),
		       COALESCE(SUM(u.used_up), 0),
		       COALESCE(SUM(u.used_down), 0),
		       COALESCE(SUM(CASE WHEN u.enabled != 0
		            AND (u.expire_at = 0 OR u.expire_at > ?)
		            AND (u.data_limit = 0 OR u.used_up + u.used_down < u.data_limit)
		            AND (`+ipLimitU+` = 0
		                 OR NOT (SELECT ip_counts FROM device_count)
		                 OR COALESCE(d.dev, 0) <= `+ipLimitU+`
		                 OR u.device_over_since = 0
		                 OR u.device_over_since > ?)
		           THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN COALESCE(d.n, 0) > 0 THEN 1 ELSE 0 END), 0)
		FROM users u
		LEFT JOIN (
		    -- n: any address seen (online); dev: the real ones (devices).
		    SELECT user_id, COUNT(DISTINCT ip) AS n,
		           COUNT(DISTINCT CASE WHEN ip LIKE '`+model.TunnelIPLike+`' THEN NULL ELSE ip END) AS dev
		    FROM connections INDEXED BY idx_connections_last_seen
		    WHERE last_seen > ? GROUP BY user_id
		) d ON d.user_id = u.id`,
		now, now-model.DeviceLimitGrace, now-model.DeviceOnlineWindow,
	).Scan(&c.Total, &c.TotalUp, &c.TotalDown, &c.Active, &c.Online)
	return c, err
}

// ExpiredUsersBefore returns users whose expiry date is older than cutoff (unix
// seconds) — the candidates for the auto-delete sweep.
//
// It keys off expire_at rather than the `status` column on purpose. status is a
// derived value that a reset or a plan change can flip back to active, and a user
// who is active again must never be deleted because they were expired last week.
// expire_at is the fact: a date in the past that nobody extended. Users with no
// expiry (expire_at = 0) are excluded — there is nothing for them to be past.
func (s *Store) ExpiredUsersBefore(cutoff int64) ([]model.User, error) {
	return s.queryUsers(`SELECT `+userCols+` FROM users
		WHERE expire_at > 0 AND expire_at <= ?
		ORDER BY id ASC`, cutoff)
}

// ipCountsAsDevice answers, for Go-side callers, the same question deviceCountCTE
// answers in SQL. A read failure keeps the historical answer: enforcing a limit the
// operator set is the safer side of an unreadable settings row.
func (s *Store) ipCountsAsDevice() bool {
	var n int
	if err := s.rdb.QueryRow(`WITH device_count AS (` + deviceCountCTE + `)
		SELECT ip_counts FROM device_count`).Scan(&n); err != nil {
		return true
	}
	return n != 0
}

// ipRules is what decides a user's address limit, in one read: whether addresses
// enforce it (ipCountsAsDevice) and the panel-wide cap for users whose device_limit
// is 0 (0 = none). A read failure keeps enforcing and answers "no default", what
// device_limit 0 always meant.
func (s *Store) ipRules() (countIP bool, ipDefault int) {
	var n, def int
	if err := s.rdb.QueryRow(`WITH device_count AS (`+deviceCountCTE+`)
		SELECT ip_counts, (SELECT ip_fallback_limit FROM settings WHERE id = 1) FROM device_count`).Scan(&n, &def); err != nil {
		return true, 0
	}
	return n != 0, max(def, 0)
}

// deviceCountCTE yields one row, ip_counts, saying whether distinct source addresses
// enforce users.device_limit. It mirrors model.Settings.CountsIPAsDevice exactly; the two
// exist because the decision is needed on both sides of the wire, and any change has to
// land in both (a test pins that they agree).
const deviceCountCTE = `SELECT CASE
	WHEN device_count_mode = 'hwid' THEN 0
	ELSE 1
	END AS ip_counts
	FROM settings WHERE id = 1`

// WorkingUsers returns users that should be in the proxy config right now:
// manually enabled AND not expired AND within their data limit AND within their
// device limit. enabled is an independent manual flag — expiry/quota/devices
// never change it, they just exclude the user from the config here.
func (s *Store) WorkingUsers(now int64) ([]model.User, error) {
	users, err := s.queryUsers(`WITH device_count AS (`+deviceCountCTE+`)
		SELECT `+userCols+` FROM users u `+workingUsersWhere+`
		ORDER BY u.id ASC`, workingUsersArgs(now)...)
	if err != nil {
		return nil, err
	}
	// The tunnel's peers are built from these users: each extra key is a peer too.
	return users, s.attachAWGDevices(users)
}

// WorkingUserIDs is WorkingUsers for a caller that only needs to know WHO: the ids,
// from the same condition, without reading every column, deriving statuses and
// decrypting every password and key. The access flush asks this every few seconds, and
// every traffic pass after a stats poll or a node's report, to learn whether the
// working set moved; with a couple of thousand users the full read was ~9x slower and
// allocated ~250x more for an answer it threw away.
func (s *Store) WorkingUserIDs(now int64) ([]int64, error) {
	rows, err := s.db.Query(`WITH device_count AS (`+deviceCountCTE+`)
		SELECT u.id FROM users u `+workingUsersWhere+`
		ORDER BY u.id ASC`, workingUsersArgs(now)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// WorkingSet answers, in one scan, the two questions asked of the user table whenever
// anything about the fleet might have moved: who belongs in the proxy config
// (WorkingUserIDs), and what speed cap each capped user has (CappedUsers).
//
// They were read separately — two scans of every user — on every node's shared read,
// and the pair is what says whether what the fleet is served has changed at all, which
// is asked far more often than the answer changes. Together they are one scan and no
// decryption: with 50,000 users, ~20ms against the ~85ms reading everything the nodes
// are given costs.
//
// caps is CappedUsers exactly, device limits included: a user over their devices is
// left out of ids but keeps their cap, because the node shapes by address and they go
// on connecting until the config that drops them lands.
func (s *Store) WorkingSet(now int64) (ids []int64, caps map[int64]int, err error) {
	// The device clause is a column here, so its arguments come before the condition's.
	args := append(deviceLimitArgs(now), liveUsersArgs(now)...)
	rows, err := s.db.Query(`WITH device_count AS (`+deviceCountCTE+`)
		SELECT u.id, `+effectiveSpeedExpr+`, `+withinDeviceLimitExpr+`
		FROM users u
		`+groupSpeedJoin+`
		`+liveUsersWhere+`
		ORDER BY u.id ASC`, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	ids, caps = []int64{}, map[int64]int{}
	for rows.Next() {
		var id int64
		var kbps int
		var working bool
		if err := rows.Scan(&id, &kbps, &working); err != nil {
			return nil, nil, err
		}
		if working {
			ids = append(ids, id)
		}
		if kbps > 0 {
			caps[id] = kbps
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return ids, caps, nil
}

// WorkingCredentials is WorkingUsers for building a proxy config: the same users in
// the same order, each carrying only what a config is made of — ID, UUID, Password,
// WGPrivateKey, AWGSlot, AWGDevices and the HWIDLimit that caps them. Every other
// field is zero, and no status is derived.
//
// A node asks for its config twice a poll and again on every wake, and the master
// rebuilds its own on every user sync. With 5000 users the full read took ~20ms of
// that, scanning thirty-odd columns and counting devices a config never looks at;
// these few columns take ~4ms.
func (s *Store) WorkingCredentials(now int64) ([]model.User, error) {
	rows, err := s.db.Query(`WITH device_count AS (`+deviceCountCTE+`)
		SELECT u.id, u.uuid, u.password, u.wg_private_key, u.awg_slot, u.hwid_limit FROM users u `+workingUsersWhere+`
		ORDER BY u.id ASC`, workingUsersArgs(now)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	// Scanned into a few fields and widened once at the end: appending whole users grew
	// a slice of large structs over and over, and decrypting after the last row gives
	// the writer's connection back sooner.
	type cred struct {
		id                 int64
		uuid, password, wg string
		slot, hwid         int
	}
	var creds []cred
	for rows.Next() {
		var c cred
		if err := rows.Scan(&c.id, &c.uuid, &c.password, &c.wg, &c.slot, &c.hwid); err != nil {
			return nil, err
		}
		creds = append(creds, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]model.User, len(creds))
	for i, c := range creds {
		out[i] = model.User{ID: c.id, UUID: c.uuid, Password: decField(c.password), WGPrivateKey: decField(c.wg), AWGSlot: c.slot, HWIDLimit: c.hwid}
	}
	return out, s.attachAWGDevices(out)
}

// workingUsersWhere is the one statement of who belongs in the proxy config, shared by
// WorkingUsers, WorkingUserIDs and WorkingCredentials so they cannot drift apart. It
// expects the device_count CTE and workingUsersArgs.
//
// device_count decides, once, whether source addresses still enforce the limit — the
// same rule model.Settings.CountsIPAsDevice states, kept in SQL so every caller of
// this query and the status derivation agree without threading a flag through six of
// them. See migration 0055 and issue #66.
const workingUsersWhere = liveUsersWhere + `
		  AND ` + withinDeviceLimitExpr

// liveUsersWhere is the part of it a device never touches: manually enabled, not
// expired, inside the data limit. WorkingSet reads it with the device clause as a
// column rather than a condition, which is how one scan answers both who is in the
// config and who has a speed cap (a user over their devices still has one).
//
// Every query using these names the users table `u`.
const liveUsersWhere = `WHERE u.enabled = 1
		  AND (u.expire_at = 0 OR u.expire_at > ?)
		  AND (u.data_limit = 0 OR u.used_up + u.used_down < u.data_limit)`

// ipLimitU is the address cap in force for the user row u, 0 = none: their own
// device_limit, none for model.IPLimitUnlimited, the panel default for 0.
// model.EffectiveIPLimit is the same rule in Go.
const ipLimitU = `(CASE WHEN u.device_limit > 0 THEN u.device_limit WHEN u.device_limit < 0 THEN 0
	ELSE (SELECT ip_fallback_limit FROM settings WHERE id = 1) END)`

// withinDeviceLimitExpr is true for a user their device limit does not exclude.
const withinDeviceLimitExpr = `(` + ipLimitU + ` = 0 OR NOT (SELECT ip_counts FROM device_count)
		       -- Not over the limit right now. Checked as well as the stamp, not instead
		       -- of it, so a user who has fallen back under is admitted even if nothing
		       -- has run to clear their stamp yet: an out-of-date stamp must never be
		       -- able to hold someone out.
		       OR (SELECT COUNT(DISTINCT c.ip) FROM connections c
		           WHERE c.user_id = u.id AND c.last_seen > ?
		             AND c.ip NOT LIKE '` + model.TunnelIPLike + `') <= ` + ipLimitU + `
		       -- Over, but not for long enough yet. See DeviceLimitGrace: an address
		       -- left behind by a network change or a carrier's address rotation leaves
		       -- the window before this expires, so it never costs anyone a cut.
		       OR u.device_over_since = 0
		       OR u.device_over_since > ?)`

func workingUsersArgs(now int64) []any {
	return append(liveUsersArgs(now), deviceLimitArgs(now)...)
}

func liveUsersArgs(now int64) []any { return []any{now} }

func deviceLimitArgs(now int64) []any {
	return []any{now - model.DeviceOnlineWindow, now - model.DeviceLimitGrace}
}

// GetUser returns one user by id.
func (s *Store) GetUser(id int64) (*model.User, error) {
	users, err := s.queryUsersOn(s.rdb, `SELECT `+userCols+` FROM users WHERE id = ?`, id)
	if err != nil {
		return nil, err
	}
	if len(users) == 0 {
		return nil, sql.ErrNoRows
	}
	return &users[0], nil
}

// GetUserByTgLinkCode resolves a pending one-time Telegram bind code to its user,
// rejecting codes that are blank, unknown, or expired.
func (s *Store) GetUserByTgLinkCode(code string) (*model.User, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return nil, sql.ErrNoRows
	}
	users, err := s.queryUsersOn(s.rdb, `SELECT `+userCols+` FROM users WHERE tg_link_code = ? LIMIT 1`, code)
	if err != nil {
		return nil, err
	}
	if len(users) == 0 {
		return nil, sql.ErrNoRows
	}
	u := &users[0]
	if !u.UserTgLinkCodeValid() {
		return nil, sql.ErrNoRows
	}
	return u, nil
}

// SetUserTgLinkCode stores (or clears, with "") a user's pending Telegram bind
// code, stamping the issue time so it can expire.
func (s *Store) SetUserTgLinkCode(userID int64, code string) error {
	at := int64(0)
	if strings.TrimSpace(code) != "" {
		at = time.Now().Unix()
	}
	_, err := s.db.Exec(
		`UPDATE users SET tg_link_code = ?, tg_link_code_at = ? WHERE id = ?`,
		code, at, userID,
	)
	return err
}

// ClearUserTgLinkCode burns a user's pending Telegram bind code (after a
// successful link or on demand).
func (s *Store) ClearUserTgLinkCode(userID int64) error {
	return s.SetUserTgLinkCode(userID, "")
}

// GetUserBySubToken resolves a subscription token to its user.
func (s *Store) GetUserBySubToken(token string) (*model.User, error) {
	if token == "" {
		return nil, sql.ErrNoRows
	}
	users, err := s.queryUsersOn(s.rdb, userBySubTokenSQL, token)
	if err != nil {
		return nil, err
	}
	if len(users) == 0 {
		return nil, sql.ErrNoRows
	}
	return &users[0], nil
}

// UpdateTraffic adds deltas to lifetime totals and records the raw counters.
func (s *Store) UpdateTraffic(id, addUp, addDown, lastUp, lastDown int64) error {
	return updateTrafficOn(s.db, id, addUp, addDown, lastUp, lastDown)
}

func updateTrafficOn(ex execer, id, addUp, addDown, lastUp, lastDown int64) error {
	_, err := ex.Exec(
		`UPDATE users SET used_up = used_up + ?, used_down = used_down + ?,
		 last_up = ?, last_down = ? WHERE id = ?`,
		addUp, addDown, lastUp, lastDown, id,
	)
	return err
}

// SetUserLimits sets the data limit (bytes), expiry (unix, 0 = none), and the
// simultaneous device cap (0 = unlimited). Does not touch the manual enabled
// flag; status is derived on read.
//
// An expiry date replaces a term waiting for the first connection; an expiry of 0
// leaves one alone. That is what the limits form means by it: a user on hold has no
// date to post back, and saving their quota must not cancel the term they were sold.
func (s *Store) SetUserLimits(id, dataLimit, expireAt int64, deviceLimit int) error {
	return setUserLimitsOn(s.db, id, dataLimit, expireAt, deviceLimit)
}

func setUserLimitsOn(ex execer, id, dataLimit, expireAt int64, deviceLimit int) error {
	_, err := ex.Exec(
		`UPDATE users SET data_limit = ?, expire_at = ?, device_limit = ?,
		   pack_data = CASE WHEN data_limit = ? THEN pack_data ELSE 0 END,
		   hold_seconds = CASE WHEN ? > 0 THEN 0 ELSE hold_seconds END
		 WHERE id = ?`,
		dataLimit, expireAt, deviceLimit, dataLimit, expireAt, id,
	)
	return err
}

// SetUserQuota sets the data limit and the device cap and nothing else. The term is
// not part of the write, so a quota saved by a caller that last read the user before
// their first connection cannot write back the term that connection replaced.
func (s *Store) SetUserQuota(id, dataLimit int64, deviceLimit int) error {
	// Bought traffic is part of the limit: it stays while the limit does, and goes
	// with a limit set anew.
	_, err := s.db.Exec(`UPDATE users SET data_limit = ?, device_limit = ?,
		pack_data = CASE WHEN data_limit = ? THEN pack_data ELSE 0 END WHERE id = ?`,
		dataLimit, deviceLimit, dataLimit, id)
	return err
}

// SetUserLimitsIfTerm writes the quota, the device cap and the term — an expiry
// date or a pending hold, never both — but only while the user's term is still the
// one the caller saw. It reports false, having written nothing, when it is not: a
// first connection or a payment moved it in the meantime, and the caller's picture
// of the user is out of date. The check and the write are one statement, so nothing
// can land between them.
func (s *Store) SetUserLimitsIfTerm(id, dataLimit, expireAt, holdSeconds int64, deviceLimit int, seenExpireAt, seenHoldSeconds int64) (bool, error) {
	res, err := s.db.Exec(`
		UPDATE users SET data_limit = ?, expire_at = ?, hold_seconds = ?, device_limit = ?,
		  pack_data = CASE WHEN data_limit = ? THEN pack_data ELSE 0 END
		WHERE id = ? AND expire_at = ? AND hold_seconds = ?`,
		dataLimit, expireAt, holdSeconds, deviceLimit, dataLimit, id, seenExpireAt, seenHoldSeconds)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// SetUserHold puts a user's term on hold until their first connection: seconds long
// once it starts, and no expiry date until then. 0 takes the hold away and leaves
// the user with no expiry — the operator sets a date separately if they want one.
func (s *Store) SetUserHold(id, seconds int64) error {
	_, err := s.db.Exec(
		`UPDATE users SET hold_seconds = ?, expire_at = CASE WHEN ? > 0 THEN 0 ELSE expire_at END
		 WHERE id = ?`, max(seconds, 0), seconds, id)
	return err
}

// SetSpeedOverride records an operator choice separately from plan writes and
// temporary throttles. Clearing it restores the current tariff in the same write.
func (s *Store) SetSpeedOverride(id int64, kbps int) error {
	_, err := s.db.Exec(`UPDATE users SET speed_override = ?,
		speed_limit = COALESCE(NULLIF(?, 0), (SELECT speed_limit FROM tariff_plans WHERE id = users.plan_id), 0)
		WHERE id = ?`, kbps, kbps, id)
	return err
}

// SetUserSpeedLimit sets the per-user bandwidth cap in kbit/s (0 = unlimited).
//
// Its own setter rather than a fourth argument to SetUserLimits: that signature is
// reached from the API, the bots and the plan machinery, and widening it would make
// every caller state a speed they have no opinion about.
func (s *Store) SetUserSpeedLimit(id int64, kbps int) error {
	return setUserSpeedLimitOn(s.db, id, kbps)
}

func setUserSpeedLimitOn(ex execer, id int64, kbps int) error {
	_, err := ex.Exec(`UPDATE users SET speed_limit = ? WHERE id = ?`, kbps, id)
	return err
}

// SetUserHWIDLimit sets how many installs may fetch the user's subscription: 0 = the
// panel-wide default, model.HWIDLimitUnlimited = the built-in ceiling, N = N. Its own
// setter, like the speed: the quota writers are reached from callers that have no
// opinion about it.
func (s *Store) SetUserHWIDLimit(id int64, n int) error {
	_, err := s.db.Exec(`UPDATE users SET hwid_limit = ? WHERE id = ?`, n, id)
	return err
}

// groupSpeedJoin attaches to each user row `u` the highest speed cap among the
// groups they belong to, as gs.kbps (NULL when none of their groups sets one).
// Highest, not lowest: groups add to what a member gets, the way their grants do.
const groupSpeedJoin = `LEFT JOIN (
		SELECT m.user_id, MAX(g.speed_limit) AS kbps
		FROM group_members m JOIN groups g ON g.id = m.group_id
		WHERE g.speed_limit > 0
		GROUP BY m.user_id) gs ON gs.user_id = u.id`

// A manual cap wins over the strongest group, which in turn wins over a
// tariff. During a throttle the ordinary cap lives in abuse_prev_speed.
const ordinarySpeedExpr = `(CASE WHEN u.abuse_action = '` + model.AbuseActionThrottle + `'
        THEN u.abuse_prev_speed ELSE u.speed_limit END)`

const effectiveSpeedExpr = `(CASE
        WHEN u.speed_override = 0 AND gs.kbps IS NOT NULL AND (u.plan_id > 0 OR ` + ordinarySpeedExpr + ` = 0)
            THEN CASE WHEN u.abuse_action = '` + model.AbuseActionThrottle + `' AND u.speed_limit > 0
                THEN MIN(gs.kbps, u.speed_limit) ELSE gs.kbps END
        WHEN u.abuse_action = '` + model.AbuseActionThrottle + `' AND u.abuse_prev_speed > 0
            THEN MIN(u.abuse_prev_speed, u.speed_limit)
        ELSE u.speed_limit END)`

// GroupSpeedLimit is the cap a user's groups give them: the highest among the groups
// that set one, 0 when none does.
func (s *Store) GroupSpeedLimit(userID int64) (int, error) {
	var kbps int
	err := s.db.QueryRow(`
		SELECT COALESCE(MAX(g.speed_limit), 0)
		FROM group_members m JOIN groups g ON g.id = m.group_id
		WHERE m.user_id = ? AND g.speed_limit > 0`, userID).Scan(&kbps)
	return kbps, err
}

// ShapedUsers returns every user with a speed cap, paired with the source addresses
// they have been seen on since `since` — everything internal/shaper needs, in one
// query rather than one per user.
//
// A capped user with no recent address is returned with none: the caller drops them
// (nothing to match on), and their absence from the result would otherwise be
// indistinguishable from having no cap.
//
// Addresses come newest-first and are capped at MaxShapedIPsPerUser. Every address
// becomes a classifier the kernel walks per packet, and the number of addresses one
// account can accrue inside the window has no natural bound — a roaming phone
// collects them honestly, and anyone sharing an account collects them faster. The
// newest few are also the right ones: they are where the traffic being shaped is.
func (s *Store) ShapedUsers(since int64) (map[int64]SpeedTarget, error) {
	rows, err := s.db.Query(`
		SELECT u.id, `+effectiveSpeedExpr+`, COALESCE(c.ip, '')
		FROM users u
		`+groupSpeedJoin+`
		LEFT JOIN connections c ON c.user_id = u.id AND c.last_seen > ?
		WHERE `+effectiveSpeedExpr+` > 0 AND u.enabled = 1
		ORDER BY u.id, c.last_seen DESC`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]SpeedTarget{}
	for rows.Next() {
		var id int64
		var kbps int
		var ip string
		if err := rows.Scan(&id, &kbps, &ip); err != nil {
			return nil, err
		}
		t := out[id]
		t.Kbps = kbps
		if ip != "" && len(t.IPs) < model.MaxShapedIPsPerUser {
			t.IPs = append(t.IPs, ip)
		}
		out[id] = t
	}
	return out, rows.Err()
}

// CappedUsers returns the speed cap of every user who currently has one and can
// actually connect, keyed by user id.
//
// Deliberately not WorkingUsers: this is read on every node's sync poll, and that
// one loads every user row and decrypts every stored password (see decField) to
// answer a question about a handful of them. The conditions below are the same ones
// WorkingUsers applies, minus the device cap — a user over their device limit is
// still worth shaping, since the limit is derived on read and they keep connecting.
func (s *Store) CappedUsers(now int64) (map[int64]int, error) {
	rows, err := s.db.Query(`
		SELECT u.id, `+effectiveSpeedExpr+` FROM users u
		`+groupSpeedJoin+`
		WHERE `+effectiveSpeedExpr+` > 0 AND u.enabled = 1
		  AND (u.expire_at = 0 OR u.expire_at > ?)
		  AND (u.data_limit = 0 OR u.used_up + u.used_down < u.data_limit)`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var id int64
		var kbps int
		if err := rows.Scan(&id, &kbps); err != nil {
			return nil, err
		}
		out[id] = kbps
	}
	return out, rows.Err()
}

// SpeedTarget is one user's cap and the addresses it applies to.
type SpeedTarget struct {
	Kbps int
	IPs  []string
}

// SetUserName updates a user's display name.
func (s *Store) SetUserName(id int64, name string) error {
	_, err := s.db.Exec(`UPDATE users SET name = ? WHERE id = ?`, name, id)
	return err
}

// AWGClaim asks for a user's tunnel identity. Key is a freshly minted private key,
// kept only if the user has none yet.
type AWGClaim struct {
	UserID int64
	Key    string
}

// AWGIdentity is a user's tunnel identity as stored: their private key and their
// place on the subnet. Slot 0 is none — the subnet had no place left.
type AWGIdentity struct {
	Key  string
	Slot int
}

// ClaimUsersAWG gives each claimed user a tunnel identity — a key (priv, encrypted at
// rest) unless they already have one, and the lowest free slot in [first, last] unless
// they already hold one — and returns what each user ends up with. A user deleted
// meanwhile is left out of the result. Written once, when a tunnel config is first
// built for the user; never rotated on its own.
//
// One transaction for the whole batch: the first tunnel a big panel brings up claims
// for every user at once, and a statement-per-commit there held the one connection
// for as long as it took to fsync them all. It is also what keeps claims consistent
// when servers build their peer lists at the same moment: only the first key sticks
// (a second would leave one server's peers holding a key the user's config no longer
// has), and no slot is handed out twice.
func (s *Store) ClaimUsersAWG(claims []AWGClaim, first, last int) (map[int64]AWGIdentity, error) {
	out := make(map[int64]AWGIdentity, len(claims))
	err := s.withTx(func(tx *sql.Tx) error {
		// The devices' extra keys share the subnet (migration 0147).
		used, err := usedAWGSlots(tx)
		if err != nil {
			return err
		}
		next := first
		for _, c := range claims {
			if _, err := tx.Exec(`UPDATE users SET wg_private_key = ? WHERE id = ? AND wg_private_key = ''`,
				encField(c.Key), c.UserID); err != nil {
				return err
			}
			var key string
			var slot int
			err := tx.QueryRow(`SELECT wg_private_key, awg_slot FROM users WHERE id = ?`, c.UserID).Scan(&key, &slot)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			if slot == 0 {
				for next <= last && used[next] {
					next++
				}
				if next <= last {
					if _, err := tx.Exec(`UPDATE users SET awg_slot = ? WHERE id = ? AND awg_slot = 0`, next, c.UserID); err != nil {
						return err
					}
					slot = next
					used[next] = true
				}
			}
			out[c.UserID] = AWGIdentity{Key: decField(key), Slot: slot}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// SetUserNote replaces the operator's note on a user.
func (s *Store) SetUserNote(id int64, note string) error {
	_, err := s.db.Exec(`UPDATE users SET note = ? WHERE id = ?`, note, id)
	return err
}

// SetUserTags replaces a user's tag list. Tags are stored in model.NormalizeTags
// form regardless of what the caller hands in, so a read never sees a variant
// spelling. The caller is expected to have validated the input first; the check
// here is a safety net, not the place a bad tag gets reported to a person.
func (s *Store) SetUserTags(id int64, tags []string) error {
	norm, ok := model.NormalizeTags(tags)
	if !ok {
		return errTagsInvalid
	}
	_, err := s.db.Exec(`UPDATE users SET tags = ? WHERE id = ?`, model.EncodeTags(norm), id)
	return err
}

// AllUserTags returns every distinct tag in use with how many users carry it —
// what the list page's tag filter and the tag editor's suggestions are built from.
func (s *Store) AllUserTags() (map[string]int, error) {
	rows, err := s.db.Query(`SELECT tags FROM users WHERE tags != ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		for _, t := range model.DecodeTags(raw) {
			out[t]++
		}
	}
	return out, rows.Err()
}

// SetSubToken replaces a user's subscription capability token. The old URL stops
// working immediately; protocol credentials (UUID/password) are unchanged.
func (s *Store) SetSubToken(id int64, token string) error {
	_, err := s.db.Exec(`UPDATE users SET sub_token = ? WHERE id = ?`, token, id)
	return err
}

// SetUserCredentials replaces a user's proxy credentials: the UUID (VLESS, NaiveProxy,
// mieru, AnyTLS, Shadowsocks keys derived from it), the password (Hysteria2) and — when
// wgKey is not "" — the WireGuard private key (AmneziaWG, WireGuard and TURN-VK
// inbounds), keeping the tunnel address. The subscription link stays.
func (s *Store) SetUserCredentials(id int64, uuid, password, wgKey string) error {
	res, err := s.db.Exec(`UPDATE users SET uuid = ?, password = ?,
		wg_private_key = CASE WHEN ? = '' THEN wg_private_key ELSE ? END WHERE id = ?`,
		uuid, encField(password), wgKey, encField(wgKey), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// GetUserByTelegramChatID resolves a linked Telegram chat to its VPN user.
func (s *Store) GetUserByTelegramChatID(chatID int64) (*model.User, error) {
	if chatID == 0 {
		return nil, sql.ErrNoRows
	}
	users, err := s.queryUsersOn(s.rdb, userByTelegramChatSQL, chatID)
	if err != nil {
		return nil, err
	}
	if len(users) == 0 {
		return nil, sql.ErrNoRows
	}
	return &users[0], nil
}

// SetUserTelegramChat links a Telegram chat to a VPN user, first detaching the
// chat from any other user (one chat ⇒ at most one account).
func (s *Store) SetUserTelegramChat(userID, chatID int64) error {
	// One transaction so the detach + attach are atomic: without it, a failure (or
	// crash) between the two statements would leave the chat unlinked from its old
	// owner and never attached to the new one.
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(detachTelegramChatSQL, chatID); err != nil {
		return err
	}
	// This chat is now actively owned, so the self-reattach slot it may have left on
	// a previously-unlinked account is consumed — drop any stale prev pointers to it
	// (including on this user) so a later unlink resolves to exactly one account.
	if _, err := tx.Exec(dropPrevTelegramChatSQL, chatID); err != nil {
		return err
	}
	// The account is actively owned now, so it keeps no "previous chat" of its own:
	// left behind, a displaced account would let that old chat restore it
	// (GetDetachedUserByPrevChat) — the Telegram its owner moved it away from.
	if _, err := tx.Exec(`UPDATE users SET tg_chat_id = ?, tg_prev_chat_id = 0 WHERE id = ?`, chatID, userID); err != nil {
		return err
	}
	return tx.Commit()
}

// MarkChatTrial records that this Telegram signed itself up — and so had its trial.
func (s *Store) MarkChatTrial(chatID int64) error {
	if chatID == 0 {
		return nil
	}
	_, err := s.db.Exec(`INSERT OR IGNORE INTO tg_trial_chats (chat_id, at) VALUES (?, ?)`, chatID, time.Now().Unix())
	return err
}

// ChatHadTrial reports whether this Telegram already signed itself up. A failed read
// answers yes: a trial wrongly withheld costs the person a purchase, one wrongly
// given away is the hole this closes.
func (s *Store) ChatHadTrial(chatID int64) bool {
	var one int
	err := s.rdb.QueryRow(`SELECT 1 FROM tg_trial_chats WHERE chat_id = ?`, chatID).Scan(&one)
	return !errors.Is(err, sql.ErrNoRows)
}

// ClaimUserTgLinkCode spends a user's link code once: false when it is not (or no
// longer) theirs — two chats confirming the same code at once get one winner.
func (s *Store) ClaimUserTgLinkCode(userID int64, code string) (bool, error) {
	res, err := s.db.Exec(
		`UPDATE users SET tg_link_code = '', tg_link_code_at = 0 WHERE id = ? AND tg_link_code = ? AND tg_link_code <> ''`,
		userID, code)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ClearUserTelegramChat unlinks a VPN user's Telegram chat, remembering the chat
// in tg_prev_chat_id so the same chat can restore this exact account (keeping its
// plan and consumed trial) by registering again — instead of getting a brand-new
// trial user. Only overwrites tg_prev_chat_id when actually detaching a chat, so a
// redundant clear can't wipe a prior pointer.
func (s *Store) ClearUserTelegramChat(userID int64) error {
	_, err := s.db.Exec(
		`UPDATE users SET tg_prev_chat_id = tg_chat_id, tg_chat_id = 0
		 WHERE id = ? AND tg_chat_id <> 0`,
		userID,
	)
	return err
}

// GetDetachedUserByPrevChat finds an account this chat was previously unlinked
// from and that is still detached (no active chat), so registration can restore
// it instead of creating a new trial user. Returns sql.ErrNoRows when none.
func (s *Store) GetDetachedUserByPrevChat(chatID int64) (*model.User, error) {
	if chatID == 0 {
		return nil, sql.ErrNoRows
	}
	users, err := s.queryUsersOn(s.rdb, detachedUserByPrevChatSQL, chatID)
	if err != nil {
		return nil, err
	}
	if len(users) == 0 {
		return nil, sql.ErrNoRows
	}
	return &users[0], nil
}

// ResetTraffic zeroes a user's usage (so a "limited" user works again) and
// re-baselines the raw counters to the supplied live Xray values, so the next
// stats poll measures the delta from now. Passing 0/0 would make the poll re-add
// the user's whole lifetime Xray total straight back onto the freshly-zeroed
// usage. Does not touch enabled or expiry — an expired user stays expired.
func (s *Store) ResetTraffic(id, lastUp, lastDown int64, now int64) error {
	// The rolling cycle starts over with the counter it belongs to. Leaving the anchor
	// where it was meant a reset done a day before the cycle rolled gave the user a
	// fresh quota that expired the next morning — and there was no other way to say
	// "start counting from now", since re-saving the same period is a no-op.
	_, err := s.db.Exec(
		`UPDATE users SET used_up=0, used_down=0, last_up=?, last_down=?,
		        last_reset_at = CASE WHEN reset_period IN ('', 'none') THEN last_reset_at ELSE ? END
		 WHERE id = ?`,
		lastUp, lastDown, now, id,
	)
	return err
}

// UsersByIDs reads several users in one query. Ids that name nobody are simply
// absent from the result, which is what makes this the "which of these exist"
// filter as well as the read.
func (s *Store) UsersByIDs(ids []int64) ([]model.User, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return s.queryUsersOn(s.rdb, `SELECT `+userCols+` FROM users WHERE id IN (`+placeholders(len(ids))+`)`, args...)
}

// ResetTrafficMany zeroes usage for several users in one transaction, each
// re-baselined to its own live counters and, like ResetTraffic, restarting a rolling
// quota cycle from now. Returns the ids it wrote — the same list back, since a
// missing id updates nothing and harms nobody.
//
// The anchor moves here for the same reason it moves in ResetTraffic, and was
// missing only because the bulk path was written separately: resetting a whole
// selection the day before their cycle rolled handed every one of them a fresh
// quota that expired the next morning.
func (s *Store) ResetTrafficMany(baselines map[int64][2]int64, now int64) ([]int64, error) {
	if len(baselines) == 0 {
		return nil, nil
	}
	done := make([]int64, 0, len(baselines))
	err := s.withTx(func(tx *sql.Tx) error {
		stmt, err := tx.Prepare(`UPDATE users SET used_up=0, used_down=0, last_up=?, last_down=?,
		        last_reset_at = CASE WHEN reset_period IN ('', 'none') THEN last_reset_at ELSE ? END
		 WHERE id = ?`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		done = done[:0]
		for id, t := range baselines {
			if _, err := stmt.Exec(t[0], t[1], now, id); err != nil {
				return err
			}
			done = append(done, id)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return done, nil
}

// SetUserTermsMany writes new terms for several users in one transaction: an expiry
// date for some, a longer pending term for those still waiting for their first
// connection. A date clears a hold, as everywhere else.
func (s *Store) SetUserTermsMany(expiries, holds map[int64]int64) error {
	if len(expiries) == 0 && len(holds) == 0 {
		return nil
	}
	return s.withTx(func(tx *sql.Tx) error {
		for id, expire := range expiries {
			if _, err := tx.Exec(`UPDATE users SET expire_at = ?, hold_seconds = 0 WHERE id = ?`, expire, id); err != nil {
				return err
			}
		}
		// expire_at = 0 in the guard: a term that started between the caller's read and
		// this write has a date now, and lengthening the spent hold would do nothing but
		// claim it had been extended.
		for id, hold := range holds {
			if _, err := tx.Exec(`UPDATE users SET hold_seconds = ? WHERE id = ? AND expire_at = 0`, hold, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// SetNotifiedExpireAt records the expiry a "runs out soon" warning was sent for.
func (s *Store) SetNotifiedExpireAt(id, expireAt int64) error {
	_, err := s.db.Exec(`UPDATE users SET notified_expire_at = ? WHERE id = ?`, expireAt, id)
	return err
}

// SetNotifiedQuotaAt marks (at != 0) or re-arms (0) the traffic warning.
func (s *Store) SetNotifiedQuotaAt(id, at int64) error {
	_, err := s.db.Exec(`UPDATE users SET notified_quota_at = ? WHERE id = ?`, at, id)
	return err
}

// SetHookExpire records the user.expiring stage that went out for a term (expireAt).
func (s *Store) SetHookExpire(id, expireAt int64, stage int) error {
	_, err := s.db.Exec(`UPDATE users SET hook_expire_at = ?, hook_expire_stage = ? WHERE id = ?`, expireAt, stage, id)
	return err
}

// SetHookQuotaAt marks (at != 0) or re-arms (0) the user.traffic_low reminder.
func (s *Store) SetHookQuotaAt(id, at int64) error {
	_, err := s.db.Exec(`UPDATE users SET hook_quota_at = ? WHERE id = ?`, at, id)
	return err
}

// SetNotifiedStatus records the status a user was last alerted about, so the
// transition detector's comparison survives a panel restart (see the 0020 migration).
func (s *Store) SetNotifiedStatus(id int64, status string) error {
	_, err := s.db.Exec(`UPDATE users SET notified_status = ? WHERE id = ?`, status, id)
	return err
}

// SetUserEnabled sets the independent manual on/off flag. Expiry/quota are
// separate and never change this.
func (s *Store) SetUserEnabled(id int64, enabled bool) error {
	_, err := s.db.Exec(`UPDATE users SET enabled = ? WHERE id = ?`, boolToInt(enabled), id)
	return err
}

// SetAbuseMeasure records the measure the panel imposed on a user for blocklist
// traffic, together with what it changed, so the lift can undo exactly that.
func (s *Store) SetAbuseMeasure(id int64, action string, until int64, prevSpeed int) error {
	_, err := s.db.Exec(`UPDATE users SET abuse_action = ?, abuse_until = ?, abuse_prev_speed = ? WHERE id = ?`,
		action, until, prevSpeed, id)
	return err
}

// ClearAbuseMeasure forgets the measure — after it was lifted, or after an operator
// overruled it by hand.
func (s *Store) ClearAbuseMeasure(id int64) error {
	_, err := s.db.Exec(`UPDATE users SET abuse_action = '', abuse_until = 0, abuse_prev_speed = 0 WHERE id = ?`, id)
	return err
}

// SetAbuseWarnedDay marks the day the user was last warned, so one day's traffic
// produces one warning however many flushes carry it.
func (s *Store) SetAbuseWarnedDay(id int64, day string) error {
	_, err := s.db.Exec(`UPDATE users SET abuse_warned_day = ? WHERE id = ?`, day, id)
	return err
}

// AbuseMeasuresDue returns the users whose measure has run its course by now.
func (s *Store) AbuseMeasuresDue(now int64) ([]model.User, error) {
	return s.queryUsers(`SELECT `+userCols+` FROM users
		WHERE abuse_action <> '' AND abuse_until > 0 AND abuse_until <= ? ORDER BY id`, now)
}

// DeleteUser removes a user and detaches them from the broadcast audience.
//
// The subscriber row survives on purpose — someone whose account was deleted is
// still in the bot, and reaching them is exactly what the "without an account" audience is
// for — but it must stop naming an account that no longer exists, or the audience
// filters read a missing user's zero values as facts about a real one.
func (s *Store) DeleteUser(id int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed
	if _, err := tx.Exec(`UPDATE tg_subscribers SET user_id = NULL WHERE user_id = ?`, id); err != nil {
		return err
	}
	if err := forgetWalletOn(tx, "?", []any{id}); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM users WHERE id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// SetUsersEnabled flips the manual enabled flag for many users in one statement,
// returning how many rows changed. Empty ids is a no-op.
func (s *Store) SetUsersEnabled(ids []int64, enabled bool) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	args := make([]any, 0, len(ids)+1)
	args = append(args, boolToInt(enabled))
	for _, id := range ids {
		args = append(args, id)
	}
	res, err := s.db.Exec(
		`UPDATE users SET enabled = ? WHERE id IN (`+placeholders(len(ids))+`)`, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// DeleteUsers removes many users in one statement, returning how many were deleted.
func (s *Store) DeleteUsers(ids []int64) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	var n int64
	err := s.withTx(func(tx *sql.Tx) error {
		// Detach the Telegram subscribers first, exactly as the single-user delete does
		// and for the same reason: tg_subscribers.user_id has no foreign key, so a row
		// deleted out from under it keeps pointing at an id that no longer exists — and
		// ids are AUTOINCREMENT, so nothing reclaims it. This path (bulk delete and the
		// retention sweep) removes the most users of any.
		if _, err := tx.Exec(
			`UPDATE tg_subscribers SET user_id = NULL WHERE user_id IN (`+placeholders(len(ids))+`)`,
			args...,
		); err != nil {
			return err
		}
		if err := forgetWalletOn(tx, placeholders(len(ids)), args); err != nil {
			return err
		}
		res, err := tx.Exec(`DELETE FROM users WHERE id IN (`+placeholders(len(ids))+`)`, args...)
		if err != nil {
			return err
		}
		n, _ = res.RowsAffected()
		return nil
	})
	return n, err
}

// placeholders returns "?,?,…" with n terms for an IN clause.
func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat("?,", n-1) + "?"
}

// deriveStatus computes the display status from the independent enabled flag and
// the expiry/quota/device conditions. Order: disabled (manual) > expired >
// limited (traffic) > device_limited > active.
func deriveStatus(enabled bool, expireAt, used, limit, now int64, activeDevices, deviceLimit int) string {
	switch {
	case !enabled:
		return model.StatusDisabled
	case expireAt > 0 && expireAt <= now:
		return model.StatusExpired
	case limit > 0 && used >= limit:
		return model.StatusLimited
	case deviceLimit > 0 && activeDevices > deviceLimit:
		return model.StatusDeviceLimited
	default:
		return model.StatusActive
	}
}

func (s *Store) queryUsers(query string, args ...any) ([]model.User, error) {
	return s.queryUsersOn(s.db, query, args...)
}

// queryUsersOn is queryUsers against a chosen connection: the read pool for a
// lookup of one user or a known handful, which answers beside the writer; the
// writer for a pass over everyone, which would otherwise hold a snapshot open
// across commits and keep the WAL from being checkpointed.
func (s *Store) queryUsersOn(db *sql.DB, query string, args ...any) ([]model.User, error) {
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	now := s.nowUnix()
	var out []model.User
	for rows.Next() {
		var u model.User
		var created int64
		var enabled, trialUsed int
		var tags string
		var mailingOff int
		if err := rows.Scan(
			&u.ID, &u.Name, &u.UUID, &u.Password, &u.SubToken, &enabled,
			&u.DataLimit, &u.ExpireAt, &u.UsedUp, &u.UsedDown, &u.LastUp, &u.LastDown, &created,
			&u.ResetPeriod, &u.LastResetAt, &u.LastSeen, &u.DeviceLimit, &u.SpeedLimit, &u.SpeedOverride, &u.TgChatID,
			&u.PlanID, &trialUsed, &u.TgLinkCode, &u.TgLinkCodeAt, &u.NotifiedStatus,
			&u.NotifiedExpireAt, &u.NotifiedQuotaAt, &u.DeviceOverSince, &u.Note, &tags, &u.WGPrivateKey,
			&u.AbuseAction, &u.AbuseUntil, &u.AbusePrevSpeed, &u.AbuseWarnedDay, &u.HoldSeconds, &u.AWGSlot,
			&u.ExtraDevices, &u.PackData, &u.HookExpireAt, &u.HookQuotaAt, &u.HookExpireStage, &mailingOff, &u.Lang,
			&u.HWIDLimit,
		); err != nil {
			return nil, err
		}
		u.Enabled = enabled != 0
		u.TrialUsed = trialUsed != 0
		u.MailingOff = mailingOff != 0
		u.Tags = model.DecodeTags(tags)
		u.Password = decField(u.Password)
		u.WGPrivateKey = decField(u.WGPrivateKey)
		u.CreatedAt = time.Unix(created, 0)
		out = append(out, u)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	s.applyUserStatusOn(db, out, now)
	return out, nil
}

// applyUserStatusOn fills each user's ActiveDevices (distinct source IPs seen
// within DeviceOnlineWindow) and derives their display status, for users read on db.
// A lookup read from the pool counts its users' devices from their own rows, on the
// pool too; a pass over everyone makes the one grouped pass on the writer.
func (s *Store) applyUserStatusOn(db *sql.DB, users []model.User, now int64) {
	if len(users) == 0 {
		return
	}
	since := now - model.DeviceOnlineWindow
	var counts map[int64]int
	if db == s.rdb {
		ids := make([]int64, len(users))
		for i := range users {
			ids[i] = users[i].ID
		}
		counts, _ = s.ActiveDeviceCountsOf(ids, since)
	} else {
		counts, _ = s.activeDeviceCounts(users, since)
	}
	countIP, ipDefault := s.ipRules()
	for i := range users {
		u := &users[i]
		u.ActiveDevices = counts[u.ID]
		u.IPLimit = model.EffectiveIPLimit(u.DeviceLimit, ipDefault)
		u.Status = userStatus(u.Enabled, u.ExpireAt, u.UsedUp+u.UsedDown, u.DataLimit, now,
			u.ActiveDevices, u.IPLimit, u.DeviceOverSince, countIP)
	}
}

// userStatus is a user's display status. The device count drives it only where
// deviceCountDecides says so.
func userStatus(enabled bool, expireAt, used, dataLimit, now int64, active, deviceLimit int, overSince int64, countIP bool) string {
	if !deviceCountDecides(deviceLimit, overSince, now, countIP) {
		deviceLimit = 0
	}
	return deriveStatus(enabled, expireAt, used, dataLimit, now, active, deviceLimit)
}

// deviceCountDecides reports whether a user's count of addresses can make them
// "device limited".
//
// The displayed count stays honest — it is how many addresses were seen — but it only
// DRIVES the status while addresses are what enforces the limit. In "hwid" mode they
// do not, and a phone changing network still read as "device limit exceeded" (issue
// #66), the bot said so, and the HWID roster it is actually capped by showed one
// device. Showing the number and enforcing it are separate decisions.
//
// Nor while the grace runs: over the limit, but nothing has happened to them yet — and
// it usually never will, because this is what a network change looks like. Saying
// "device limit exceeded" here would put the panel, the API and the bot in the
// position of announcing a cut that the enforcement query is not making.
func deviceCountDecides(deviceLimit int, overSince, now int64, countIP bool) bool {
	return countIP && deviceLimit > 0 && overSince != 0 && overSince <= now-model.DeviceLimitGrace
}

// activeDeviceCounts is ActiveDeviceCounts for the users being read. A read of one
// user — every subscription fetch, bot command and API lookup — counted the devices
// of everyone online to keep a single number: 2.7ms with 5000 users online. One user
// is counted from their own rows instead, the way the working-set condition does, in
// 0.05ms.
func (s *Store) activeDeviceCounts(users []model.User, since int64) (map[int64]int, error) {
	if len(users) != 1 {
		return s.ActiveDeviceCounts(since)
	}
	var n int
	if err := s.db.QueryRow(
		`SELECT COUNT(DISTINCT ip) FROM connections WHERE user_id = ? AND last_seen > ?`+notTunnelIP,
		users[0].ID, since).Scan(&n); err != nil {
		return nil, err
	}
	return map[int64]int{users[0].ID: n}, nil
}

// StampDeviceOverLimit records, for every user, when they first went over their device
// limit — the clock DeviceLimitGrace runs against. Called after new sightings land.
//
// Kept out of WorkingUsers because that is a read, called from six places, and this is
// the one write the rule needs: the grace has to measure from a moment, and a moment
// cannot be derived from the connections table after the fact.
//
// Arming and disarming are separate statements over an id list rather than one UPDATE
// with a correlated count, so the cost is one grouped pass (ActiveDeviceCounts) plus at
// most two writes that touch only the rows actually changing state — usually none.
func (s *Store) StampDeviceOverLimit(now int64) error {
	// In "hwid" mode addresses do not enforce anything, so nothing should carry a stamp:
	// left armed, it would cut people the moment an operator switched back to "auto".
	if !s.ipCountsAsDevice() {
		_, err := s.db.Exec(`UPDATE users SET device_over_since = 0 WHERE device_over_since <> 0`)
		return err
	}
	counts, err := s.ActiveDeviceCounts(now - model.DeviceOnlineWindow)
	if err != nil {
		return err
	}
	rows, err := s.db.Query(`SELECT id, ` + ipLimitU + `, device_over_since FROM users u
		WHERE ` + ipLimitU + ` > 0 OR device_over_since <> 0`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var arm, disarm []int64
	for rows.Next() {
		var id, since int64
		var limit int
		if err := rows.Scan(&id, &limit, &since); err != nil {
			return err
		}
		over := limit > 0 && counts[id] > limit
		switch {
		case over && since == 0:
			arm = append(arm, id)
		case !over && since != 0:
			disarm = append(disarm, id)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(arm) == 0 && len(disarm) == 0 {
		return nil
	}
	// In chunks: a big base can arm or disarm more users in one tick than SQLite
	// takes bound parameters in one statement.
	return s.withTx(func(tx *sql.Tx) error {
		const chunk = 900
		for start := 0; start < len(arm); start += chunk {
			part := arm[start:min(start+chunk, len(arm))]
			args := make([]any, 0, len(part)+1)
			args = append(args, now)
			for _, id := range part {
				args = append(args, id)
			}
			if _, err := tx.Exec(`UPDATE users SET device_over_since = ?
				WHERE id IN (`+placeholders(len(part))+`)`, args...); err != nil {
				return err
			}
		}
		for start := 0; start < len(disarm); start += chunk {
			part := disarm[start:min(start+chunk, len(disarm))]
			args := make([]any, len(part))
			for i, id := range part {
				args[i] = id
			}
			if _, err := tx.Exec(`UPDATE users SET device_over_since = 0
				WHERE id IN (`+placeholders(len(part))+`)`, args...); err != nil {
				return err
			}
		}
		return nil
	})
}

// SetUserCreatedAt moves a user's join date — what the funnel counts by. For tests
// and data brought over from elsewhere.
func (s *Store) SetUserCreatedAt(id, at int64) error {
	_, err := s.db.Exec(`UPDATE users SET created_at = ? WHERE id = ?`, at, id)
	return err
}

// ClaimSelfRotate records that a user reissues their own link now, unless they did
// within the last `every` seconds; it reports whether they may.
func (s *Store) ClaimSelfRotate(userID, now, every int64) (bool, error) {
	res, err := s.db.Exec(`UPDATE users SET self_rotated_at = ? WHERE id = ? AND self_rotated_at <= ?`,
		now, userID, now-every)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// TGChangedAt is when a user's account was last linked to a Telegram by its code.
func (s *Store) TGChangedAt(userID int64) (int64, error) {
	var at int64
	err := s.db.QueryRow(`SELECT tg_changed_at FROM users WHERE id = ?`, userID).Scan(&at)
	return at, err
}

// ClaimTGLink records that a user's account is linked to a Telegram by its code now.
// A move from another Telegram (change) is refused when the last link was within
// `every` seconds; it reports whether the link may go ahead.
func (s *Store) ClaimTGLink(userID, now, every int64, change bool) (bool, error) {
	q, args := `UPDATE users SET tg_changed_at = ? WHERE id = ?`, []any{now, userID}
	if change && every > 0 {
		q += ` AND tg_changed_at <= ?`
		args = append(args, now-every)
	}
	res, err := s.db.Exec(q, args...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ReleaseSelfRotate takes back a claim whose reissue failed, so the user is not held
// for the whole interval by an error of ours.
func (s *Store) ReleaseSelfRotate(userID, at int64) error {
	_, err := s.db.Exec(`UPDATE users SET self_rotated_at = 0 WHERE id = ? AND self_rotated_at = ?`, userID, at)
	return err
}
