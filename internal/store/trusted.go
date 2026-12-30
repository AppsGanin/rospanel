package store

import (
	"encoding/json"
	"net/netip"
	"strings"
)

// TrustedNets returns the stored list of networks the panel never bans on its own
// (migration 0073), as it was normalized on save. A blank or unreadable column is
// the empty list: trusting nobody is how every ban behaved before the list existed.
func (s *Store) TrustedNets() ([]string, error) {
	var raw string
	if err := s.db.QueryRow(`SELECT trusted_nets FROM settings WHERE id = 1`).Scan(&raw); err != nil {
		return nil, err
	}
	out := []string{}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &out); err != nil || out == nil {
			return []string{}, nil
		}
	}
	return out, nil
}

// SetTrustedNets stores the list. Callers normalize first.
func (s *Store) SetTrustedNets(nets []string) error {
	if nets == nil {
		nets = []string{}
	}
	b, err := json.Marshal(nets)
	if err != nil {
		return err
	}
	return s.setSetting("trusted_nets", string(b))
}

// TrustedNodeIPs reads only address fields. Older panels kept seen_ip after
// revocation, so only use sync addresses while a permanent token exists.
func (s *Store) TrustedNodeIPs() (map[netip.Addr]bool, error) {
	rows, err := s.rdb.Query(`SELECT host, CASE WHEN token_hash != '' THEN seen_ip ELSE '' END
 FROM nodes WHERE enabled = 1 AND deleted_at = 0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ips := make(map[netip.Addr]bool)
	for rows.Next() {
		var host, seen string
		if err := rows.Scan(&host, &seen); err != nil {
			return nil, err
		}
		if a, err := netip.ParseAddr(host); err == nil && a.Zone() == "" {
			ips[a.Unmap()] = true
		}
		for _, ip := range strings.Fields(seen) {
			if a, err := netip.ParseAddr(ip); err == nil && a.Zone() == "" && a.IsGlobalUnicast() {
				ips[a.Unmap()] = true
			}
		}
	}
	return ips, rows.Err()
}
