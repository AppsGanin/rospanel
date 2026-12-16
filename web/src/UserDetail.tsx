import { UserPluginPanel } from "./PluginSurfaces";
import { useEffect, useRef, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { QRCodeSVG } from 'qrcode.react'
import {
  banIP,
  MAX_DEVICE_LIMIT,
  deleteUser,
  genUserTelegramLink,
  getBilling,
  getStatsSeries,
  getUserConnections,
  getUserDevices,
  getUserHappLink,
  unbanIP,
  unbindUserDevice,
  resetUserTraffic,
  rotateSubToken,
  resetUserUUID,
  messageUser,
  unlinkUserTelegram,
  setResetPeriod,
  setUserEnabled,
  setUserMailing,
  setUserLimits,
  setPersonalSpeed,
  setUserPlan,
  setUserGroups,
  listGroups,
  type Connection,
  type DailyPoint,
  type DeviceList,
  type Group,
  type SubClient,
  type TariffPlan,
  type User,
} from './api'
import {
  dateToUnixEndOfDay,
  ipLimitOptions,
  hwidLimitOptions,
  fmtBytes,
  fmtDuration,
  fmtExpire,
  fmtLastSeen,
  fmtQuota,
  fmtSpeed,
  fmtTerm,
  gbToBytes,
  groupSpeedCap,
  isOnline,
  localDay,
  quotaOptions,
  ranges,
  resetPeriods,
  speedLimitOptions,
  termModes,
  unixToLocalDate,
} from './format'

import { HtmlEditor } from './HtmlEditor'
import { useMessageHooks } from './messageHooks'
import { errMessage, notifyError, notifySuccess } from './notify'
import { TrafficArea } from './charts'
import { NodeTrafficSplit } from './NodeTrafficSplit'
import { ABUSE_WINDOW_DAYS, AbuseList } from './AbuseList'
import { UserEventsModal } from './UserEventsModal'
import { AWGKeysPanel } from './AWGKeysPanel'
import { UserLaneSplit, useUserClients } from './UserUsage'
import { HWIDDevicesModal } from './HWIDDevicesModal'
import { IPDevicesModal } from './IPDevicesModal'
import { inPanelTz } from './tz'
import {
  Button,
  cn,
  Code,
  CustomizableSelect,
  DatePicker,
  Drawer,
  IconButton,
  IconCalendar,
  IconCheck,
  IconBan,
  IconClose,
  IconUnlock,
  IconCopy,
  IconExternal,
  IconKey,
  IconShield,
  IconPencil,
  IconRestart,
  IconSend,
  IconTable,
  IconTrash,
  Modal,
  Mono,
  Panel,
  ReadOnly,
  SegmentedControl,
  Select,
  SettingRow,
  ShowMore,
  Switch,
  TextInput,
  useConfirm,
  useCopy,
} from './ui'
import i18n, { locale } from './i18n'
import { useCan } from './role'
import { ExtendUserModal, RenameModal } from './UserModals'
import { GroupChip, NoteAndTags } from './UserNotes'
import { UserWallet } from './UserWallet'

// planSelectData builds the tariff dropdown: "manual" plus enabled plans, and a
// fallback entry if the user is on a plan that's hidden/disabled (so the current
// value still resolves to a label).
function planSelectData(plans: TariffPlan[], user: User) {
  const data = [
    { value: '0', label: i18n.t('userDetail.manual') },
    ...plans
      .filter((p) => p.enabled)
      .map((p) => ({
        value: String(p.id),
        label: p.name,
      })),
  ]
  if (user.plan_id && !data.some((o) => o.value === String(user.plan_id))) {
    data.push({
      value: String(user.plan_id),
      label: user.plan_name || i18n.t('userDetail.planNum', { id: user.plan_id }),
    })
  }
  return data
}




// StateRow is one fact about the account: what it is on the left, muted; what it
// says on the right, mono when it is a number. Rows divide; they are not boxed.
// One read-only fact about the account, in the row shape the settings screens use.
// DevTab is which list the Devices card shows: the addresses the account connects
// from (each carrying the apps that refreshed the subscription from it), or the
// installs bound by HWID. The two are different axes, so they stay two tabs.
type DevTab = 'ip' | 'hwid'

// IP_PAGE is how many addresses the card lists before "show more".
const IP_PAGE = 5

function StateRow({ label, children }: { label: string; children: ReactNode }) {
  return (
    <SettingRow
      label={label}
      control={<span className="text-xs text-ink">{children}</span>}
    />
  )
}

export function UserDetail({
  user,
  onClose,
  onChanged,
  userBotEnabled,
  onOpenUser,
}: {
  user: User | null
  onClose: () => void
  onChanged: () => void
  userBotEnabled: boolean
  // onOpenUser switches the card to another user (the one who invited this one, say).
  onOpenUser?: (id: number) => void
}) {
  const { t } = useTranslation()
  const [series, setSeries] = useState<DailyPoint[]>([])
  const [conns, setConns] = useState<Connection[]>([])
  // The address a ban or unban is in flight for, so a second click cannot race it.
  const [banBusy, setBanBusy] = useState<string | null>(null)
  // The user the card shows now: a ban's reply must not write one user's addresses
  // into the card after it switched to another.
  const shownUser = useRef<number | undefined>(undefined)
  shownUser.current = user?.id
  // Bound installs (HWID). Null until the first load, and left empty when the
  // operator hasn't switched device binding on — the whole block then stays hidden.
  const [bound, setBound] = useState<DeviceList | null>(null)
  const [range, setRange] = useState('30')
  const [billingOn, setBillingOn] = useState(false)
  const [plans, setPlans] = useState<TariffPlan[]>([])
  const [tgLink, setTgLink] = useState<{ url: string; mins: number } | null>(null)
  const [eventsOpen, setEventsOpen] = useState(false)
  const [devicesOpen, setDevicesOpen] = useState(false)
  const [ipPage, setIpPage] = useState(IP_PAGE)
  // The address table: everything the card's short rows leave out.
  const [ipDetailsOpen, setIpDetailsOpen] = useState(false)
  const [devTabPicked, setDevTab] = useState<DevTab>('ip')
  const clients = useUserClients(user?.id ?? 0)
  // HWID is not a tab while binding is off: a pick of it falls back to addresses.
  const devTab: DevTab = devTabPicked === 'hwid' && !bound?.enabled ? 'ip' : devTabPicked
  const [msgOpen, setMsgOpen] = useState(false)
  const hooks = useMessageHooks()
  // The bot delivers to a linked chat; anyone else hears it through the external
  // system, when one takes user.message.
  const viaBot = !!user?.telegram_linked && userBotEnabled
  const [msgText, setMsgText] = useState('')
  const [msgMedia, setMsgMedia] = useState<File | null>(null)
  const msgFileRef = useRef<HTMLInputElement>(null)
  const [sending, setSending] = useState(false)
  const [allGroups, setAllGroups] = useState<Group[]>([])
  const [sel, setSel] = useState<Set<number>>(new Set())
  const [groupQuery, setGroupQuery] = useState('')
  const [savingGroups, setSavingGroups] = useState(false)
  // The limits section is a draft: a tariff and four caps are one decision, and
  // applying each keystroke would reconcile Xray five times for one edit.
  const [dPlan, setDPlan] = useState('0')
  const [dExpire, setDExpire] = useState('')
  // The manual term: an end date, or a number of days starting on the first connection.
  const [dTerm, setDTerm] = useState('date')
  const [dHoldDays, setDHoldDays] = useState('30')
  // Whether the days were typed. Until they are, a pending term keeps its exact
  // seconds — one set through the API need not be whole days, and rounding it for the
  // field must not rewrite it on an unrelated save.
  const [dHoldEdited, setDHoldEdited] = useState(false)
  const [dLimitGb, setDLimitGb] = useState('0')
  const [dDeviceLimit, setDDeviceLimit] = useState('0')
  const [dHWIDLimit, setDHWIDLimit] = useState('0')
  const [dSpeedLimit, setDSpeedLimit] = useState('0')
  const [dReset, setDReset] = useState('none')
  const [savingLimits, setSavingLimits] = useState(false)
  const [renaming, setRenaming] = useState(false)
  const [extendOpen, setExtendOpen] = useState(false)
  const email = useCopy()
  const happCopy = useCopy()
  const { confirm, confirmNode } = useConfirm()
  const canManage = useCan('users.manage')
  const canDelete = useCan('users.delete')
  const canBillingView = useCan('billing.view')
  // The ban routes need security.manage; can_ban already says whether the address may be banned.
  const canBan = useCan('security.manage')
  // The encrypted Happ link is asked for on its own — each one is an RSA encryption,
  // too dear to carry in the user list — and exists only while the operator has it
  // switched on: "" hides the row. A rotated token is a new address, so a new link.
  const [happLink, setHappLink] = useState('')
  const userId = user?.id
  const subUrl = user?.sub_url

  // biome-ignore lint/correctness/useExhaustiveDependencies: resets the card for a new user; resetLimitDraft is defined below and closes over `user`, so re-running it on a user change is the whole point
  useEffect(() => {
    setTgLink(null) // a one-time bind link is per-user; don't leak it across switches
    setEventsOpen(false) // ditto for the journal — never show one user's trail over another
    setRenaming(false)
    setExtendOpen(false)
    setSel(new Set((user?.groups ?? []).map((g) => g.id)))
    setGroupQuery('')
    resetLimitDraft()
  }, [user])

  // A different user is a different card: whatever the previous one had loaded must
  // not sit under the new name while the requests are in flight. Keyed on the id, not
  // on the object, so a refreshed copy of the same user keeps the open tab and list.
  // biome-ignore lint/correctness/useExhaustiveDependencies: the id is the trigger; the body only resets state
  useEffect(() => {
    setConns([])
    setBound(null)
    setDevTab('ip')
    setDevicesOpen(false)
    setIpDetailsOpen(false)
    setIpPage(IP_PAGE)
  }, [userId])

  useEffect(() => {
    setHappLink('')
    if (!userId || !subUrl) return
    let alive = true
    getUserHappLink(userId)
      .then((d) => alive && setHappLink(d.link))
      .catch(() => {})
    return () => {
      alive = false
    }
  }, [userId, subUrl])

  // All groups, for the access-group selector. Loaded once the card opens.
  useEffect(() => {
    if (!user) return
    let alive = true
    listGroups()
      .then((g) => alive && setAllGroups(g))
      .catch(() => {})
    return () => {
      alive = false
    }
  }, [user])

  useEffect(() => {
    if (!user) {
      setSeries([])
      return
    }
    let alive = true // guard against an out-of-order response after a user switch
    const from = localDay(Number(range) - 1)
    getStatsSeries({ user_id: user.id, from, to: localDay(0) })
      .then((d) => alive && setSeries(d))
      .catch(() => {})
    return () => {
      alive = false
    }
  }, [user, range])

  useEffect(() => {
    if (!user) {
      setConns([])
      return
    }
    let alive = true
    const load = () =>
      getUserConnections(user.id)
        .then((d) => alive && setConns(d))
        .catch(() => {})
    load()
    const t = setInterval(load, 30_000)
    return () => {
      alive = false
      clearInterval(t)
    }
  }, [user])

  useEffect(() => {
    if (!user) {
      setBound(null)
      return
    }
    let alive = true
    const load = () =>
      getUserDevices(user.id)
        .then((d) => alive && setBound(d))
        .catch(() => {})
    load()
    // Same cadence as the connection list: a device appears when its app refreshes
    // the subscription, which is minutes apart, not seconds.
    const t = setInterval(load, 30_000)
    return () => {
      alive = false
      clearInterval(t)
    }
  }, [user])

  // Tariffs (only meaningful when billing is enabled); loaded once the card opens.
  useEffect(() => {
    if (!user) return
    let alive = true
    getBilling()
      .then((b) => {
        if (!alive) return
        setBillingOn(!!b.enabled)
        setPlans(b.plans ?? [])
      })
      .catch(() => {})
    return () => {
      alive = false
    }
  }, [user])

  const chart = series.map((p) => ({ day: p.day.slice(5), up: p.up, down: p.down }))
  const fail = (e: unknown) => notifyError(errMessage(e))

  const speedChanged = Number(dSpeedLimit) !== (user?.speed_override ?? 0)
  const groupCap = groupSpeedCap(user?.groups)
  const planSpeed = plans.find((plan) => String(plan.id) === dPlan)?.speed_limit
  const autoSpeed = groupCap?.kbps ?? planSpeed ?? 0
  const speedData = speedLimitOptions().map((option) =>
    option.value === '0'
      ? { ...option, label: t('userDetail.speedAuto', { speed: fmtSpeed(autoSpeed) }) }
      : option,
  )

  const used = user ? user.used_up + user.used_down : 0
  const limit = user?.data_limit ?? 0
  const percent = limit > 0 ? Math.floor((used / limit) * 1000) / 10 : 0

  async function resetTraffic() {
    if (!user || !canManage) return
    const ok = await confirm({
      title: t('userDetail.resetTrafficTitle'),
      body: t('userDetail.resetTrafficBody', { name: user.name }),
      confirmLabel: t('usersPanel.reset'),
      danger: true,
    })
    if (ok) resetUserTraffic(user.id).then(onChanged).catch(fail)
  }

  const quotaData = user
    ? quotaOptions().some((o) => o.value === dLimitGb)
      ? quotaOptions()
      : [...quotaOptions(), { value: dLimitGb, label: fmtBytes(user.data_limit) }]
    : quotaOptions()

  // resetLimitDraft snaps the draft back to what the server says the user is.
  function resetLimitDraft() {
    setDPlan(String(user?.plan_id || 0))
    setDExpire(unixToLocalDate(user?.expire_at ?? 0))
    const holding = !!user && user.expire_at === 0 && (user.hold_seconds ?? 0) > 0
    setDTerm(holding ? 'hold' : 'date')
    setDHoldDays(holding && user ? String(Math.floor(user.hold_seconds / 86400)) : '30')
    setDHoldEdited(false)
    setDLimitGb(user && user.data_limit ? String(user.data_limit / (1024 * 1024 * 1024)) : '0')
    setDDeviceLimit(String(user?.device_limit ?? 0))
    setDHWIDLimit(String(user?.hwid_limit ?? 0))
    setDSpeedLimit(String(user?.speed_override ?? 0))
    setDReset(user?.reset_period || 'none')
  }

  const planManaged = billingOn && dPlan !== '0'
  // Whether the account is waiting for its first connection right now, and what the
  // draft says its term should be.
  const heldNow = !!user && user.expire_at === 0 && (user.hold_seconds ?? 0) > 0
  const dHoldSeconds =
    heldNow && user && !dHoldEdited
      ? user.hold_seconds
      : Math.floor(Number(dHoldDays) || 0) * 86400
  const termDirty =
    user != null &&
    (dTerm === 'hold'
      ? !heldNow || dHoldSeconds !== user.hold_seconds
      : heldNow || dExpire !== unixToLocalDate(user.expire_at))

  const limitsDirty =
    user != null &&
    (speedChanged || dPlan !== String(user.plan_id || 0) ||
      (!planManaged &&
        (termDirty ||
          gbToBytes(Number(dLimitGb)) !== user.data_limit ||
          Number(dDeviceLimit) !== (user.device_limit ?? 0) ||
          Number(dHWIDLimit) !== (user.hwid_limit ?? 0) ||
          dReset !== (user.reset_period || 'none'))))

  // Order matters: applying a tariff overwrites the quota, the device cap and the
  // reset cycle (planWriteFor, core/manager_billing.go), so the plan goes first and
  // hand-set limits only follow when the account is on "manual".
  const saveLimitDraft = async () => {
    if (!user) return
    setSavingLimits(true)
    try {
      const planChanged = dPlan !== String(user.plan_id || 0)
      if (planChanged) await setUserPlan(user.id, Number(dPlan))
      if (dPlan !== '0' && speedChanged) await setPersonalSpeed(user.id, Number(dSpeedLimit))
      if (dPlan === '0') {
        // The term only when it was edited: an untouched one is left to the server,
        // which may know better by now. A hold goes with no date, a date with no hold.
        await setUserLimits(user.id, {
          data_limit: gbToBytes(Number(dLimitGb)),
          device_limit: Number(dDeviceLimit),
          // Only when changed: the server reads a speed it is sent as the operator
          // overruling a blocklist throttle, and a quota save is not that.
          speed_limit: speedChanged ? Number(dSpeedLimit) : undefined,
          // Also after a move off a tariff: that write reset it, and the form still
          // shows the number it had.
          hwid_limit:
            planChanged || Number(dHWIDLimit) !== (user.hwid_limit ?? 0)
              ? Number(dHWIDLimit)
              : undefined,
          term: termDirty
            ? {
                expire_at: dTerm === 'hold' ? 0 : dateToUnixEndOfDay(dExpire),
                hold_seconds: dTerm === 'hold' ? dHoldSeconds : 0,
                seen_expire_at: user.expire_at,
                seen_hold_seconds: user.hold_seconds ?? 0,
              }
            : undefined,
        })
        if (dReset !== (user.reset_period || 'none')) await setResetPeriod(user.id, dReset)
      }
      onChanged()
      notifySuccess(t('common.saved'))
    } catch (e) {
      fail(e)
      // A refused term means the card is out of date; bring it up to the server's.
      onChanged()
    } finally {
      setSavingLimits(false)
    }
  }

  // Group membership is applied on a button, not per chip: each save reconciles Xray,
  // so toggling several groups at once should be one restart, not several.
  const current = new Set((user?.groups ?? []).map((g) => g.id))
  const groupsDirty =
    user != null && (sel.size !== current.size || [...sel].some((id) => !current.has(id)))
  const toggleGroup = (id: number, on: boolean) =>
    setSel((prev) => {
      const next = new Set(prev)
      if (on) next.add(id)
      else next.delete(id)
      return next
    })
  const resetGroups = () => setSel(new Set(current))
  const applyGroups = () => {
    if (!user) return
    setSavingGroups(true)
    setUserGroups(user.id, [...sel])
      .then(onChanged)
      .then(() => notifySuccess(t('userDetail.groupsUpdated')))
      .catch(fail)
      .finally(() => setSavingGroups(false))
  }
  // A user whose selected groups limit access but grant nothing between them sees no
  // connections at all — a silent lockout (a group whose grants were swept still
  // limits). Groups that do not limit access take no part. Warn before it's applied.
  const limitingSelected = allGroups.filter((g) => sel.has(g.id) && g.limits_access)
  const selectedGrantCount = limitingSelected.reduce((n, g) => n + (g.grants?.length ?? 0), 0)
  const groupsLockOut = limitingSelected.length > 0 && selectedGrantCount === 0
  const groupQ = groupQuery.trim().toLowerCase()
  const selectedGroups = allGroups.filter((g) => sel.has(g.id))
  const availableGroups = allGroups.filter(
    (g) => !sel.has(g.id) && (!groupQ || g.name.toLowerCase().includes(groupQ)),
  )
  const showGroupSearch = allGroups.length > 8

  // Unbinding frees a slot immediately — the device can rebind on its next fetch, so
  // this is "let them re-add it", not a ban. Confirmed all the same: for the owner it
  // means their app stops updating until it refetches.
  const unbindDevice = async (hwid?: string) => {
    if (!user) return
    const ok = await confirm({
      title: t(hwid ? 'userDetail.unbindTitle' : 'userDetail.unbindAllTitle'),
      body: t(hwid ? 'userDetail.unbindBody' : 'userDetail.unbindAllBody', { name: user.name }),
      confirmLabel: t('common.delete'),
      danger: true,
    })
    if (!ok) return
    try {
      await unbindUserDevice(user.id, hwid ? { hwid } : { all: true })
      setBound(await getUserDevices(user.id))
    } catch (e) {
      fail(e)
    }
  }

  // A ban drops the address on every server until it is lifted, for everyone behind
  // it — hence the confirmation. Unbanning lifts every ban on it, whatever placed it.
  const banConn = async (ip: string) => {
    if (!user) return
    const ok = await confirm({
      title: t('userDetail.banTitle', { ip }),
      body: t('userDetail.banBody'),
      confirmLabel: t('userDetail.ban'),
      danger: true,
    })
    if (!ok) return
    await changeBan(ip, user.id, () => banIP(ip, user.id))
  }
  const unbanConn = async (ip: string) => {
    if (!user) return
    await changeBan(ip, user.id, () => unbanIP(ip))
  }
  const changeBan = async (ip: string, id: number, change: () => Promise<unknown>) => {
    if (banBusy) return
    setBanBusy(ip)
    try {
      await change()
      const fresh = await getUserConnections(id)
      if (shownUser.current === id) setConns(fresh)
    } catch (e) {
      fail(e)
    } finally {
      setBanBusy(null)
    }
  }

  // A tunnel address (WireGuard) is listed but is no device: the counts leave it out, as the
  // server's device count does.
  const deviceConns = conns.filter((c) => !c.tunnel)
  const activeConnCount = user ? deviceConns.filter((c) => isOnline(c.last_seen)).length : 0
  // Which installs last refreshed the subscription from each address. The address is
  // the one a fetch came from, not the one the tunnel uses (a phone fetches over
  // Wi-Fi and tunnels over mobile), so a chip is a hint about who is behind the IP.
  // Installs whose address is gone from the list (an old fetch, a row recorded before
  // the address was kept) get a group of their own under it.
  const clientsByIP = new Map<string, SubClient[]>()
  const clientsWithoutAddress: SubClient[] = []
  for (const c of clients) {
    if (c.ip && deviceConns.some((k) => k.ip === c.ip)) {
      clientsByIP.set(c.ip, [...(clientsByIP.get(c.ip) ?? []), c])
    } else {
      clientsWithoutAddress.push(c)
    }
  }
  // Devices are the longest list in the card (the server hands over up to 20 IPs) and
  // sit between two sections the operator scrolls to, so only the most recent few are
  // open by default. Which apps are behind an address is the "Подробнее" table's job.
  const ipRows = conns.slice(0, Math.min(ipPage, conns.length))
  const ipRest = conns.length - ipRows.length

  return (
    <>
    <Drawer
      open={!!user}
      onClose={onClose}
      side="right"
      title={
        user ? (
          <span className="flex min-w-0 items-center gap-2">
            <span
              className={cn(
                'size-2 shrink-0 rounded-full',
                isOnline(user.last_seen) ? 'bg-success' : 'bg-gray-400',
              )}
            />
            <span className="truncate text-[15px] font-bold text-ink">{user.name}</span>
            <Mono className="shrink-0 text-[11px] font-normal text-ink-muted">
              {user.system_email}
            </Mono>
            <button
              type="button"
              onClick={() => email.copy(user.system_email)}
              className="shrink-0 text-gray-400 transition hover:text-accent"
              title={t('common.copy')}
            >
              {email.copied ? <IconCheck size={14} /> : <IconCopy size={14} />}
            </button>
          </span>
        ) : undefined
      }
    >
      {user && (
        <div className="flex flex-col gap-3.5">
          {/* 1. Banners, each only for its own state. */}
          {user.status === 'device_limited' && (
            <p className="warning-tint rounded-lg px-3 py-2 text-xs text-warning">
              {t('userDetail.bannerDeviceLimit', {
                active: user.active_devices,
                limit: user.ip_limit,
              })}
            </p>
          )}
          {user.status === 'expired' && (
            <p className="danger-tint rounded-lg px-3 py-2 text-xs text-danger">
              {t('userDetail.bannerExpired', { date: fmtExpire(user.expire_at) })}
            </p>
          )}
          {user.abuse_action && user.abuse_until && (
            <p className="warning-tint rounded-lg px-3 py-2 text-xs text-warning">
              {t(
                user.abuse_action === 'disable'
                  ? 'userDetail.abuseDisabled'
                  : 'userDetail.abuseThrottled',
                { when: new Date(user.abuse_until * 1000).toLocaleString(locale(), inPanelTz()) },
              )}
            </p>
          )}

          {/* 2. What is done to an account most often, and then what is done to the
                 account itself. Icons with their word in the title, like every other
                 row of actions in the panel. */}
          <div className="flex flex-wrap items-center gap-1">
            {/* No page behind the link (switched off, none of the operator's): no button. */}
            {!user.no_sub_page && (
            <IconButton
              variant="filled"
              color="brand"
              title={t('userDetail.subLink')}
              // Through the panel, which signs a fresh preview link at the click: with
              // the operator's own subscription page set, the plain link would go there.
              href={`api/users/${user.id}/sub-page`}
              target="_blank"
            >
              <IconExternal />
            </IconButton>
            )}
            {canManage && (
            <>
            <IconButton title={t('usersPanel.extend')} onClick={() => setExtendOpen(true)}>
              <IconCalendar size={16} />
            </IconButton>
            <IconButton
              title={t('usersPanel.resetTraffic')}
              onClick={resetTraffic}
            >
              <IconRestart />
            </IconButton>
            <IconButton title={t('userDetail.rename')} onClick={() => setRenaming(true)}>
              <IconPencil />
            </IconButton>
            {/* A broadcast to one person: through the bot to a linked chat, or to the
                external system that takes user.message. With neither the button could
                only ever produce an error. */}
            {(viaBot || hooks.message) && (
              <IconButton title={t('userDetail.sendMessage')} onClick={() => setMsgOpen(true)}>
                <IconSend />
              </IconButton>
            )}
            <IconButton
              title={t('userDetail.rotate')}
              onClick={async () => {
                const ok = await confirm({
                  title: t('userDetail.rotateTitle'),
                  body: t('userDetail.rotateBody'),
                  confirmLabel: t('userDetail.rotateConfirm'),
                  danger: true,
                })
                if (!ok) return
                rotateSubToken(user.id)
                  .then(() => {
                    notifySuccess(t('userDetail.rotated'))
                    onChanged()
                  })
                  .catch(fail)
              }}
            >
              <IconKey />
            </IconButton>
            <IconButton
              title={t('userDetail.resetUUID')}
              onClick={async () => {
                const ok = await confirm({
                  title: t('userDetail.resetUUIDTitle'),
                  body: t('userDetail.resetUUIDBody'),
                  confirmLabel: t('userDetail.resetUUIDConfirm'),
                  danger: true,
                })
                if (!ok) return
                resetUserUUID(user.id)
                  .then(() => {
                    notifySuccess(t('userDetail.uuidReset'))
                    onChanged()
                  })
                  .catch(fail)
              }}
            >
              <IconShield size={16} />
            </IconButton>
            </>
            )}
            <IconButton title={t('events.title')} onClick={() => setEventsOpen(true)}>
              <IconTable />
            </IconButton>
            {canDelete && (
            <IconButton
              color="red"
              title={t('userDetail.deleteUser')}
              onClick={async () => {
                const ok = await confirm({
                  title: t('userDetail.deleteTitle'),
                  body: t('userDetail.deleteBody', { name: user.name }),
                  confirmLabel: t('common.delete'),
                  danger: true,
                })
                if (ok) {
                  deleteUser(user.id)
                    .then(() => {
                      onChanged()
                      onClose()
                    })
                    .catch(fail)
                }
              }}
            >
              <IconTrash />
            </IconButton>
            )}
          </div>

          {/* 3. State: what the account is right now. The switch applies at once —
                 it is a switch; everything else here is read-only. */}
          <ReadOnly when={!canManage}>
          <Panel title={t('userDetail.state')}>
            <StateRow label={t('usersPanel.subscription')}>
              <Switch
                checked={user.enabled}
                onChange={(v) => setUserEnabled(user.id, v).then(onChanged).catch(fail)}
              />
            </StateRow>
            <StateRow label={t('usersPanel.colTraffic')}>
              <Mono>{fmtQuota(used, limit)}</Mono>
            </StateRow>
            <StateRow label={t('usersPanel.colExpires')}>
              <Mono>{fmtTerm(user.expire_at, user.hold_seconds)}</Mono>
            </StateRow>
            <StateRow label={t('userDetail.devices')}>
              <Mono className={user.status === 'device_limited' ? 'text-warning' : undefined}>
                {user.ip_limit > 0
                  ? `${user.active_devices}/${user.ip_limit}`
                  : String(activeConnCount)}
              </Mono>
            </StateRow>
            <StateRow label={t('userDetail.lastOnline')}>
              <Mono>{fmtLastSeen(user.last_seen)}</Mono>
            </StateRow>
            <StateRow label={t('userDetail.mailing')}>
              <Switch
                checked={user.mailing !== false}
                onChange={(v) => setUserMailing(user.id, v).then(onChanged).catch(fail)}
              />
            </StateRow>
            <StateRow label={t('userDetail.lang')}>
              <Mono>{user.lang ? user.lang.toUpperCase() : '—'}</Mono>
            </StateRow>
            <StateRow label={t('groups.title')}>
              {!(user.groups ?? []).some((g) => g.limits_access) ? (
                <span className="text-ink-muted">{t('userDetail.allConnections')}</span>
              ) : (
                <span className="text-accent">
                  {(user.groups ?? []).map((g) => g.name).join(', ')}
                </span>
              )}
            </StateRow>
          </Panel>
          </ReadOnly>

          {/* 4. Devices, in one card: the addresses the account connects from (always —
                 a router or any client that sends no HWID shows up only there), the
                 installs bound by HWID when binding is on, and the apps that fetch the
                 subscription. */}
          <Panel
            title={t('userDetail.devicesAll')}
            aside={
              <SegmentedControl
                size="xs"
                nav
                value={devTab}
                onChange={(v) => setDevTab(v as DevTab)}
                data={[
                  { value: 'ip', label: `IP · ${deviceConns.length}` },
                  ...(bound?.enabled
                    ? [{ value: 'hwid', label: `HWID · ${bound.devices.length}` }]
                    : []),
                ]}
              />
            }
          >
            {devTab === 'ip' && (
              <>
                <div className="flex min-h-9 items-center justify-between gap-2 border-b border-gray-100 px-3.5 py-1.5">
                  <span className="text-xs text-ink-muted">
                    {user.ip_limit > 0
                      ? t('userDetail.activeOfLimit', {
                          active: activeConnCount,
                          limit: user.ip_limit,
                          total: deviceConns.length,
                        })
                      : t('userDetail.activeTotal', {
                          active: activeConnCount,
                          total: deviceConns.length,
                        })}
                  </span>
                  {conns.length > 0 && (
                    <Button variant="subtle" size="xs" nav onClick={() => setIpDetailsOpen(true)}>
                      {t('userDetail.devDetails')}
                    </Button>
                  )}
                </div>
                {conns.length === 0 ? (
                  <p className="px-3.5 py-3 text-xs text-ink-muted">
                    {t('userDetail.noConnections')}
                  </p>
                ) : (
                  <>
                    {ipRows.map((c) => (
                      <div
                        key={c.ip}
                        className={cn(
                          'border-b border-gray-100 px-3.5 py-2.5 last:border-0',
                          c.banned && 'bg-gray-50',
                        )}
                      >
                        <div className="flex items-center justify-between gap-3">
                          <span className="flex min-w-0 items-center gap-2">
                            <span
                              className={cn(
                                'size-1.5 shrink-0 rounded-full',
                                c.banned
                                  ? 'bg-gray-300'
                                  : isOnline(c.last_seen)
                                    ? 'bg-success'
                                    : 'bg-gray-400',
                              )}
                            />
                            <Mono
                              className={cn('truncate text-xs', c.banned ? 'text-ink-muted' : 'text-ink')}
                            >
                              {c.ip}
                            </Mono>
                            {c.tunnel && (
                              <span className="shrink-0 text-[11px] text-ink-muted">
                                {c.tunnel_via?.length ? c.tunnel_via.join(' · ') : t('userDetail.tunnelConn')}
                              </span>
                            )}
                          </span>
                          <span className="flex shrink-0 items-center gap-2">
                            <Mono
                              className="text-[11px] text-ink-muted"
                              title={`${t('userDetail.lastConnect')}\n${t('userDetail.approxHint', {
                                time: fmtDuration(c.approx_seconds),
                                count: c.count,
                              })}`}
                            >
                              {fmtLastSeen(c.last_seen)}
                            </Mono>
                            {/* One slot on every row, button or not, so the rows keep one
                                height and the times one column; the negative margin keeps the
                                button from making its row taller than a row of text. */}
                            {canBan && (
                              <span className="-my-1 flex size-6 shrink-0 items-center justify-center">
                                {c.banned ? (
                                  <IconButton
                                    compact
                                    disabled={banBusy !== null}
                                    title={t('userDetail.unban')}
                                    onClick={() => unbanConn(c.ip)}
                                  >
                                    <IconUnlock size={16} />
                                  </IconButton>
                                ) : (
                                  c.can_ban && (
                                    <IconButton
                                      compact
                                      color="red"
                                      disabled={banBusy !== null}
                                      title={t('userDetail.ban')}
                                      onClick={() => banConn(c.ip)}
                                    >
                                      <IconBan size={16} />
                                    </IconButton>
                                  )
                                )}
                              </span>
                            )}
                          </span>
                        </div>
                      </div>
                    ))}
                    {ipRest > 0 && (
                      <div className="px-3.5 py-2">
                        <ShowMore rest={ipRest} onClick={() => setIpPage((n) => n + 20)} />
                      </div>
                    )}
                  </>
                )}
              </>
            )}
            {devTab === 'hwid' && bound?.enabled && (
              <ReadOnly when={!canManage}>
                <div className="flex min-h-9 items-center justify-between gap-2 border-b border-gray-100 px-3.5 py-1.5">
                  <span className="text-xs text-ink-muted">
                    {bound.limit > 0
                      ? t('userDetail.boundOfLimit', {
                          count: bound.devices.length,
                          limit: bound.limit,
                        })
                      : t('userDetail.boundTotal', { count: bound.devices.length })}
                  </span>
                  {bound.devices.length > 0 && (
                    <span className="flex items-center gap-1">
                      <Button variant="subtle" size="xs" nav onClick={() => setDevicesOpen(true)}>
                        {t('userDetail.devDetails')}
                      </Button>
                      <Button variant="subtle" color="red" size="xs" onClick={() => unbindDevice()}>
                        {t('userDetail.unbindAll')}
                      </Button>
                    </span>
                  )}
                </div>
              {bound.devices.length === 0 ? (
                <p className="px-3.5 py-3 text-xs text-ink-muted">
                  {t('userDetail.noBoundDevices')}
                </p>
              ) : (
                bound.devices.map((d) => {
                  // No address here: it is where the subscription was last fetched
                  // from, which the list of addresses above tells better.
                  const os = [d.os, d.os_version].filter(Boolean).join(' ')
                  return (
                    <div
                      key={d.hwid}
                      className="flex items-center justify-between gap-3 border-b border-gray-100 px-3.5 py-2.5 last:border-0"
                    >
                      <span className="flex min-w-0 flex-col" title={d.hwid}>
                        {/* The identifier itself first: it is what the binding is on,
                            and what an operator matches against a user's report. */}
                        <Mono className="truncate text-xs text-ink">{d.hwid}</Mono>
                        {[d.model, os].filter(Boolean).length > 0 && (
                          <span className="truncate text-xs text-ink-muted">
                            {[d.model, os].filter(Boolean).join(' · ')}
                          </span>
                        )}
                      </span>
                      <span className="flex shrink-0 items-center gap-3">
                        <Mono className="text-[11px] text-ink-muted" title={t('userDetail.lastSubFetch')}>
                          {fmtLastSeen(d.last_seen)}
                        </Mono>
                        <IconButton
                          color="red"
                          title={t('userDetail.unbind')}
                          onClick={() => unbindDevice(d.hwid)}
                        >
                          <IconClose size={16} />
                        </IconButton>
                      </span>
                    </div>
                  )
                })
              )}
              </ReadOnly>
            )}
          </Panel>

          {/* 4c. AmneziaWG keys, one per device beyond the main one. */}
          <AWGKeysPanel userId={user.id} userName={user.name} canManage={canManage} />

          {/* 5. Tariff and limits. A tariff owns the quota, the device cap and the
                 reset cycle, so under one the fields are shown disabled rather than
                 hidden: the operator sees what the plan set, and why they cannot
                 edit it. Fields are a draft until Save. */}
          <ReadOnly when={!canManage}>
          <Panel title={t('userDetail.planAndLimits')}>
            {billingOn && (
              <SettingRow
                label={t('userDetail.plan')}
                hint={planManaged ? t('userDetail.planHint') : undefined}
                field={
                  <Select
                    data={planSelectData(plans, user)}
                    value={dPlan}
                    onChange={setDPlan}
                  />
                }
              />
            )}
            <SettingRow
              label={t('usersPanel.termMode')}
              field={
                <Select
                  data={termModes()}
                  value={dTerm}
                  onChange={setDTerm}
                  disabled={planManaged}
                />
              }
            />
            {dTerm === 'hold' && !planManaged ? (
              <SettingRow
                label={t('usersPanel.holdDays')}
                hint={t('userDetail.holdHint')}
                field={
                  <TextInput
                    type="number"
                    value={dHoldDays}
                    onChange={(v) => {
                      setDHoldDays(v.replace(/\D/g, ''))
                      setDHoldEdited(true)
                    }}
                  />
                }
              />
            ) : (
              <SettingRow
                label={t('usersPanel.validUntil')}
                field={
                  <DatePicker value={dExpire} onChange={setDExpire} disabled={planManaged} />
                }
              />
            )}
            <SettingRow
              label={t('usersPanel.trafficLimit')}
              field={
                <Select
                  data={quotaData}
                  value={dLimitGb}
                  onChange={setDLimitGb}
                  disabled={planManaged}
                />
              }
            >
              {limit > 0 && (
                <div className="flex flex-col gap-1.5 text-xs">
                  <div className="flex flex-wrap items-center justify-between gap-x-2 tabular-nums">
                    <span>{t('userDetail.quotaUsed', { value: fmtQuota(used, limit) })}</span>
                    <Mono>{percent}%</Mono>
                  </div>
                  <div className="h-1.5 overflow-hidden rounded-full bg-gray-200">
                    <div
                      className={used >= limit ? 'h-full bg-warning' : 'h-full bg-brand-600'}
                      style={{ width: `${Math.min(percent, 100)}%` }}
                    />
                  </div>
                  <div className="flex flex-wrap items-center justify-between gap-x-2">
                    <span className="text-ink-muted">
                      {t('userDetail.quotaLeft', { value: fmtBytes(Math.max(0, limit - used)) })}
                    </span>
                    {canManage && (
                      <Button variant="subtle" size="xs" onClick={resetTraffic}>
                        <IconRestart size={14} />
                        {t('usersPanel.resetTraffic')}
                      </Button>
                    )}
                  </div>
                </div>
              )}
            </SettingRow>
            <SettingRow
              label={t('userDetail.deviceLimit')}
              hint={t('userDetail.deviceLimitHint')}
              field={
                <CustomizableSelect
                  data={ipLimitOptions(bound?.ip_default_limit ?? 0)}
                  value={dDeviceLimit}
                  format={(n) => t('devices.count', { count: n })}
                  max={MAX_DEVICE_LIMIT}
                  onChange={setDDeviceLimit}
                  disabled={planManaged}
                />
              }
            />
            {bound?.enabled && (
              <SettingRow
                label={t('userDetail.hwidLimit')}
                hint={t('userDetail.hwidLimitHint')}
                field={
                  <CustomizableSelect
                    data={hwidLimitOptions(bound.default_limit)}
                    value={dHWIDLimit}
                    format={(n) => t('devices.count', { count: n })}
                    max={MAX_DEVICE_LIMIT}
                    onChange={setDHWIDLimit}
                    disabled={planManaged}
                  />
                }
              />
            )}
            <SettingRow
              label={t('userDetail.speedLimit')}
              hint={
                groupCap && dSpeedLimit === '0'
                  ? t('userDetail.groupSpeedInForce', {
                      name: groupCap.name,
                      speed: fmtSpeed(groupCap.kbps),
                    })
                  : t('userDetail.speedLimitHint')
              }
              field={
                <CustomizableSelect
                  data={speedData}
                  value={dSpeedLimit}
                  format={fmtSpeed}
                  units={[
                    { factor: 1, label: t('speed.unitKbit') },
                    { factor: 1000, label: t('speed.unitMbit') },
                  ]}
                  onChange={setDSpeedLimit}
                />
              }
            />
            <SettingRow
              label={t('usersPanel.autoReset')}
              field={
                <Select
                  data={resetPeriods()}
                  value={dReset}
                  onChange={setDReset}
                  disabled={planManaged}
                />
              }
            />
            {limitsDirty && (
              <SettingRow
                control={
                  <span className="flex gap-2">
                    <Button
                      size="xs"
                      variant="light"
                      color="gray"
                      onClick={resetLimitDraft}
                      disabled={savingLimits}
                    >
                      {t('common.cancel')}
                    </Button>
                    <Button
                      size="xs"
                      loading={savingLimits}
                      disabled={!planManaged && dTerm === 'hold' && dHoldSeconds <= 0}
                      onClick={saveLimitDraft}
                    >
                      {t('common.save')}
                    </Button>
                  </span>
                }
              />
            )}
          </Panel>
          </ReadOnly>

          {/* What plugins know about this account, and their buttons for it. */}
          <UserPluginPanel userId={user.id} onChanged={onChanged} />

          {/* The balance, its ledger and the referral standing — billing's to see. */}
          {billingOn && canBillingView && <UserWallet userId={user.id} onOpenUser={onOpenUser} />}

          {/* 6. The operator's own annotation of the account. */}
          <ReadOnly when={!canManage}>
          <Panel title={t('userDetail.noteAndTags')}>
            <NoteAndTags user={user} onChanged={onChanged} />
          </Panel>
          </ReadOnly>

          {/* Access groups: which connections this account may use. Applied on a
              button because each save reconciles Xray — several toggles should be
              one restart, not several. */}
          {allGroups.length > 0 && (
            <ReadOnly when={!canManage}>
            <Panel
              title={t('groups.title')}
              aside={
                <span className="text-[11px] text-ink-muted">
                  {sel.size === 0
                    ? t('userDetail.allConnections')
                    : t('groups.nSelected', { count: sel.size })}
                </span>
              }
            >
              <SettingRow>
                {selectedGroups.length > 0 ? (
                  <div className="flex flex-wrap gap-1.5">
                    {selectedGroups.map((g) => (
                      <GroupChip
                        key={g.id}
                        name={g.name}
                        count={g.grants?.length ?? 0}
                        state="on"
                        onClick={() => toggleGroup(g.id, false)}
                      />
                    ))}
                  </div>
                ) : (
                  <p className="text-[11px] text-ink-muted">{t('userDetail.noGroups')}</p>
                )}
              </SettingRow>

              {(availableGroups.length > 0 || groupQ) && (
                <SettingRow label={t('userDetail.addToGroup')}>
                  <div className="flex flex-col gap-1.5">
                    {showGroupSearch && (
                      <TextInput
                        value={groupQuery}
                        onChange={setGroupQuery}
                        placeholder={t('userDetail.searchGroup')}
                      />
                    )}
                    {availableGroups.length > 0 ? (
                      <div className="flex flex-wrap gap-1.5">
                        {availableGroups.map((g) => (
                          <GroupChip
                            key={g.id}
                            name={g.name}
                            count={g.grants?.length ?? 0}
                            state="add"
                            onClick={() => toggleGroup(g.id, true)}
                          />
                        ))}
                      </div>
                    ) : (
                      <p className="text-[11px] text-ink-muted">{t('common.nothingFound')}</p>
                    )}
                  </div>
                </SettingRow>
              )}

              {groupsLockOut && (
                <SettingRow
                  hint={
                    <span className="text-warning">{t('userDetail.groupsGrantNothing')}</span>
                  }
                />
              )}

              {groupsDirty && (
                <SettingRow
                  control={
                    <span className="flex gap-2">
                      <Button
                        size="xs"
                        variant="light"
                        color="gray"
                        onClick={resetGroups}
                        disabled={savingGroups}
                      >
                        {t('common.cancel')}
                      </Button>
                      <Button size="xs" loading={savingGroups} onClick={applyGroups}>
                        {t('common.apply')}
                      </Button>
                    </span>
                  }
                />
              )}
            </Panel>
            </ReadOnly>
          )}

          {/* The subscription itself: the QR an operator hands over, and the link. */}
          <Panel title={t('usersPanel.subscription')} pad bodyClassName="flex flex-col gap-3">
            <div className="flex justify-center">
              <div className="rounded-lg bg-onaccent p-3">
                <QRCodeSVG value={user.sub_url} size={168} />
              </div>
            </div>
            <Code block copy>{user.sub_url}</Code>
            {happLink && (
              <div className="flex items-center justify-between gap-2">
                <span className="text-xs text-ink-muted">{t('userDetail.happLink')}</span>
                <Button size="xs" variant="light" onClick={() => happCopy.copy(happLink)}>
                  {t(happCopy.copied ? 'common.copied' : 'common.copy')}
                </Button>
              </div>
            )}
          </Panel>

          <ReadOnly when={!canManage}>
          <Panel title="Telegram">
            {user.telegram_linked ? (
              <>
                <SettingRow
                  label={t('userDetail.botLinked')}
                  control={
                    <span className="flex items-center gap-2">
                      <IconButton
                        color="red"
                        title={t('userDetail.unlink')}
                        onClick={async () => {
                          const ok = await confirm({
                            title: t('userDetail.unlinkTitle'),
                            body: t('userDetail.unlinkBody'),
                            confirmLabel: t('userDetail.unlink'),
                            danger: true,
                          })
                          if (ok) unlinkUserTelegram(user.id).then(onChanged).catch(fail)
                        }}
                      >
                        <IconClose size={16} />
                      </IconButton>
                    </span>
                  }
                />
                {!!user.tg_chat_id && (
                  <SettingRow
                    label="Telegram ID"
                    control={<Code copy>{String(user.tg_chat_id)}</Code>}
                  />
                )}
                {user.source && (
                  <SettingRow label={t('userDetail.source')} control={<Code>{user.source}</Code>} />
                )}
                {user.external_id && (
                  <SettingRow
                    label={t('userDetail.externalId')}
                    control={<Code copy>{user.external_id}</Code>}
                  />
                )}
                {user.blacklisted && (
                  <p className="danger-tint rounded-lg px-3 py-2 text-xs text-danger">
                    {t('userDetail.blacklisted')}
                    {user.blacklist_reason ? `: ${user.blacklist_reason}` : ''}
                  </p>
                )}
              </>
            ) : user.telegram_link ? (
              <SettingRow
                hint={
                  tgLink ? t('userDetail.linkNote', { mins: tgLink.mins }) : t('userDetail.linkHint')
                }
                control={
                  <IconButton
                    title={t('userDetail.getLink')}
                    onClick={() =>
                      genUserTelegramLink(user.id)
                        .then((r) =>
                          setTgLink({ url: r.deep_link, mins: Math.round(r.expires_sec / 60) }),
                        )
                        .catch(fail)
                    }
                  >
                    <IconKey />
                  </IconButton>
                }
              >
                {tgLink && <Code block copy>{tgLink.url}</Code>}
              </SettingRow>
            ) : (
              <SettingRow hint={t('userDetail.enableUserBot')} />
            )}
          </Panel>
          </ReadOnly>

          <Panel title={t('userDetail.traffic')} pad bodyClassName="flex flex-col gap-3">
            <SegmentedControl fullWidth value={range} onChange={setRange} data={ranges()} />
            {chart.length === 0 ? (
              <p className="py-3 text-center text-xs text-ink-muted">{t('stats.noData')}</p>
            ) : (
              <>
                <TrafficArea data={chart} height={180} fmt={fmtBytes} />
                <NodeTrafficSplit
                  userId={user.id}
                  from={localDay(Number(range) - 1)}
                  to={localDay(0)}
                />
                <UserLaneSplit
                  userId={user.id}
                  from={localDay(Number(range) - 1)}
                  to={localDay(0)}
                />
              </>
            )}
          </Panel>

          <Panel
            title={t('stats.blocklistMatches')}
            aside={
              <span className="text-xs text-ink-muted">
                {t('stats.window', { count: ABUSE_WINDOW_DAYS })}
              </span>
            }
          >
            <AbuseList userId={user.id} first={5} />
          </Panel>

        </div>
      )}
    </Drawer>

    {/* Renaming happens in a dialog rather than in the drawer header: the header is
        520px shared with the id and the close button, and an input there had nowhere
        to grow. */}
    {user && (
      <RenameModal
        user={user}
        open={renaming}
        onClose={() => setRenaming(false)}
        onChanged={onChanged}
      />
    )}
    {user && (
      <ExtendUserModal
        user={user}
        open={extendOpen}
        onClose={() => setExtendOpen(false)}
        onChanged={onChanged}
      />
    )}

    {user && (
      <IPDevicesModal
        open={ipDetailsOpen}
        onClose={() => setIpDetailsOpen(false)}
        userName={user.name}
        conns={conns}
        clientsByIP={clientsByIP}
        withoutAddress={clientsWithoutAddress}
        limit={user.ip_limit}
        active={activeConnCount}
        canBan={canBan}
        banBusy={banBusy}
        onBan={banConn}
        onUnban={unbanConn}
      />
    )}

    {user && bound?.enabled && (
      <HWIDDevicesModal
        open={devicesOpen}
        onClose={() => setDevicesOpen(false)}
        userName={user.name}
        devices={bound.devices}
        limit={bound.limit}
        canManage={canManage}
        onUnbind={unbindDevice}
      />
    )}

    {/* Nested inside the detail modal on purpose: closing it (Esc / backdrop) returns
        to the user card rather than dismissing both. */}
    {user && (
      <UserEventsModal
        userID={user.id}
        userName={user.name}
        open={eventsOpen}
        onClose={() => setEventsOpen(false)}
      />
    )}
    {user && (
      <Modal
        open={msgOpen}
        onClose={() => setMsgOpen(false)}
        title={t('userDetail.messageTo', { name: user.name })}
      >
        <HtmlEditor
          value={msgText}
          onChange={setMsgText}
          rows={5}
          placeholder={t('userDetail.messagePlaceholder')}
        />
        <p className="mt-1 text-xs text-ink-muted">
          {msgMedia
            ? t('userDetail.captionLimit', { n: [...msgText].length })
            : `${[...msgText].length} / 4096`}
          {!viaBot && ` · ${t('userDetail.messageViaHook')}`}
        </p>
        {viaBot && (
        <div className="mt-3">
          <input
            ref={msgFileRef}
            type="file"
            className="hidden"
            onChange={(e) => setMsgMedia(e.target.files?.[0] ?? null)}
          />
          {msgMedia ? (
            <div className="flex flex-wrap items-center gap-2">
              <span className="text-sm text-ink">📎 {msgMedia.name}</span>
              <Button
                variant="subtle"
                size="xs"
                onClick={() => {
                  setMsgMedia(null)
                  if (msgFileRef.current) msgFileRef.current.value = ''
                }}
              >
                {t('userDetail.removeAttachment')}
              </Button>
            </div>
          ) : (
            <Button
              variant="light"
              size="sm"
              onClick={() => msgFileRef.current?.click()}
            >
              {t('userDetail.attachFile')}
            </Button>
          )}
        </div>
        )}
        <div className="mt-5 flex justify-end gap-2">
          <Button variant="light" color="gray" onClick={() => setMsgOpen(false)}>
            {t('common.cancel')}
          </Button>
          <Button
            loading={sending}
            disabled={
              (!msgText.trim() && !msgMedia) ||
              [...msgText].length > (msgMedia ? 1024 : 4096)
            }
            onClick={async () => {
              setSending(true)
              try {
                const res = await messageUser(user.id, msgText.trim(), msgMedia)
                setMsgText('')
                setMsgMedia(null)
                setMsgOpen(false)
                notifySuccess(t(res.telegram ? 'userDetail.messageSent' : 'userDetail.messageSentHook'))
              } catch (e) {
                notifyError(errMessage(e))
              } finally {
                setSending(false)
              }
            }}
          >
            {t('userDetail.send')}
          </Button>
        </div>
      </Modal>
    )}
    {confirmNode}
    </>
  )
}
