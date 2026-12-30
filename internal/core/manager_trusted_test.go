package core

import (
	"strings"
	"testing"

	"github.com/AppsGanin/rospanel/internal/model"
	"github.com/AppsGanin/rospanel/internal/store"
)

// A trusted network is one the three automatic bans leave alone. Each of them is
// driven here through the exact decision it makes — the firewall call itself is a
// no-op off Linux, so what is checked is whether the ban would have been placed.

func TestTrustedAddressIsNeverBannedForProxyPasswords(t *testing.T) {
	t.Parallel()
	m := bulkTestManager(t)
	m.guard = newBruteGuard()
	if err := m.SaveTrustedNets([]string{"198.51.100.0/24"}); err != nil {
		t.Fatal(err)
	}
	for i := range 3 * bruteMaxTries {
		if m.noteProxyAuthReject("198.51.100.20") {
			t.Fatalf("a trusted address earned a ban on failure %d", i+1)
		}
	}
	banned := false
	for range bruteMaxTries {
		banned = banned || m.noteProxyAuthReject("203.0.113.20")
	}
	if !banned {
		t.Error("an untrusted address was not banned after the threshold — the guard itself is off")
	}
}

func TestTrustedScannerIsRecordedButNotBlocked(t *testing.T) {
	t.Parallel()
	m := bulkTestManager(t)
	if err := m.SetProbeBlock(true); err != nil {
		t.Fatal(err)
	}
	if err := m.SaveTrustedNets([]string{"2001:db8::/32"}); err != nil {
		t.Fatal(err)
	}
	if m.probeBlockDue("2001:db8::7") {
		t.Error("a trusted scanner is due a firewall block")
	}
	if !m.probeBlockDue("203.0.113.7") {
		t.Error("an untrusted scanner is not due a block with auto-blocking on")
	}
}

func TestTrustedAddressIsRefusedOnRecordButNotBlocked(t *testing.T) {
	t.Parallel()
	m := bulkTestManager(t)
	u, _ := m.CreateUser(adminCtx(), "office", 0, 0)
	p := model.ConnPolicy{Mode: model.ConnPolicyBlock, Countries: []string{"NL"}, Enforce: true}
	if err := m.SaveConnPolicy(p); err != nil {
		t.Fatal(err)
	}
	if err := m.SaveTrustedNets([]string{"203.0.113.10"}); err != nil {
		t.Fatal(err)
	}
	m.applyPolicyVerdict(u.ID, "203.0.113.10", p.Decide("NL", 0, ""), p)
	if got, _ := m.BlockedIPs(10); len(got) != 0 {
		t.Fatalf("a trusted address was blocked: %+v", got)
	}
	found := false
	for _, e := range trail(t, m, u.ID) {
		if e.Action == model.EventPolicyRefused {
			found = true
			if d := fmtDetails(e.Details); !strings.Contains(d, "blocked:false") {
				t.Errorf("the journal says the trusted address was blocked: %v", e.Details)
			}
		}
	}
	if !found {
		t.Error("the refusal of a trusted address left no journal row")
	}
}

// Trusting a network lifts what is already banned inside it — an office adds itself
// because it was just cut off — and nothing outside it.
func TestTrustingANetworkLiftsItsBans(t *testing.T) {
	t.Parallel()
	m := bulkTestManager(t)
	m.guard = newBruteGuard()
	p := model.ConnPolicy{Mode: model.ConnPolicyBlock, Countries: []string{"NL"}, Enforce: true}
	if err := m.SaveConnPolicy(p); err != nil {
		t.Fatal(err)
	}
	v := p.Decide("NL", 0, "")
	m.applyPolicyVerdict(0, "198.51.100.9", v, p)
	m.applyPolicyVerdict(0, "203.0.113.9", v, p)
	for range bruteMaxTries {
		m.noteProxyAuthReject("198.51.100.30")
	}

	if err := m.SaveTrustedNets([]string{"198.51.100.0/24"}); err != nil {
		t.Fatal(err)
	}
	blocked, _ := m.BlockedIPs(10)
	if len(blocked) != 1 || blocked[0].IP != "203.0.113.9" {
		t.Errorf("after trusting 198.51.100.0/24 the policy still blocks %+v — want only 203.0.113.9", blocked)
	}
	m.guard.mu.Lock()
	_, remembered := m.guard.banned["198.51.100.30"]
	m.guard.mu.Unlock()
	if remembered {
		t.Error("the brute-force guard still remembers a ban inside the trusted network")
	}
}

func TestTrustedNetsAreSavedNormalizedAndBadListsAreRefused(t *testing.T) {
	t.Parallel()
	m := bulkTestManager(t)
	if err := m.SaveTrustedNets([]string{"198.51.100.7/24", " 203.0.113.1 "}); err != nil {
		t.Fatal(err)
	}
	if err := m.SaveTrustedNets([]string{"203.0.113.2", "0.0.0.0/0"}); err == nil {
		t.Fatal("a list trusting the whole internet was accepted")
	}
	// Read back through the store, not the cache: the refused save must not have
	// reached either.
	stored, err := m.store.TrustedNets()
	if err != nil {
		t.Fatal(err)
	}
	want := "198.51.100.0/24,203.0.113.1/32"
	if strings.Join(stored, ",") != want || strings.Join(m.TrustedNets(), ",") != want {
		t.Errorf("stored %v, cached %v — want %s", stored, m.TrustedNets(), want)
	}
	if m.Trusted("203.0.113.2") {
		t.Error("an address from the refused list is trusted")
	}
}

func TestTrustedNodeLifecycle(t *testing.T) {
	t.Parallel()
	m := nodeTestManager(t)
	const ip = "198.51.100.9"
	p := model.ConnPolicy{Mode: model.ConnPolicyBlock, Countries: []string{"NL"}, Enforce: true}
	m.applyPolicyVerdict(0, ip, p.Decide("NL", 0, ""), p)
	if got, err := m.BlockedIPs(10); err != nil || len(got) != 1 {
		t.Fatalf("before creation: %v %v", got, err)
	}
	n, err := m.CreateNode("test", ip)
	if err != nil {
		t.Fatal(err)
	}
	if !m.Trusted(ip) || m.Trusted("198.51.100.10") {
		t.Fatal("expected only the node host to be trusted")
	}
	if got, err := m.BlockedIPs(10); err != nil || len(got) != 0 {
		t.Fatalf("after creation: %v %v", got, err)
	}
	if err := m.SaveTrustedNets([]string{"203.0.113.1"}); err != nil {
		t.Fatal(err)
	}
	if !m.Trusted(ip) {
		t.Fatal("saving manual entries lost the node")
	}
	if err := m.UpdateNode(n.ID, store.NodeEdit{Name: n.Name, Host: "2001:db8::1"}); err != nil {
		t.Fatal(err)
	}
	if m.Trusted(ip) || !m.Trusted("2001:db8::1") {
		t.Fatal("trust did not follow host change")
	}
	for _, enabled := range []bool{false, true} {
		if err := m.SetNodeEnabled(n.ID, enabled); err != nil {
			t.Fatal(err)
		}
		if m.Trusted("2001:db8::1") != enabled {
			t.Fatalf("enabled=%v", enabled)
		}
	}
	if err := m.DeleteNode(n.ID); err != nil {
		t.Fatal(err)
	}
	if m.Trusted("2001:db8::1") || !m.Trusted("203.0.113.1") {
		t.Fatal("wrong trust after deletion")
	}
}

func TestTrustedNodesAtBoot(t *testing.T) {
	t.Parallel()
	m := nodeTestManager(t)
	for name, host := range map[string]string{"a": "192.0.2.1", "b": "::ffff:192.0.2.1", "c": "node.example.com"} {
		if _, err := m.store.CreateNode(name, host, ""); err != nil {
			t.Fatal(err)
		}
	}
	m.ApplyPolicyBlocksAtBoot()
	if got := m.TrustedNodeIPs(); len(got) != 1 || got[0] != "192.0.2.1" || !m.Trusted(got[0]) {
		t.Fatalf("trusted nodes: %v", got)
	}
	if len(m.TrustedNets()) != 0 {
		t.Fatal("node leaked into editable list")
	}
}

func joinTestNode(t *testing.T, m *Manager, id int64) string {
	t.Helper()
	join, err := m.IssueJoinToken(id)
	if err != nil {
		t.Fatal(err)
	}
	n, token, err := m.ConsumeJoinToken(join)
	if err != nil || n == nil {
		t.Fatalf("join: %v", err)
	}
	return token
}

func TestTrustedNodeSyncAddresses(t *testing.T) {
	t.Parallel()
	m := nodeTestManager(t)
	n, err := m.CreateNode("domain", "node.example.com")
	if err != nil {
		t.Fatal(err)
	}
	token := joinTestNode(t, m, n.ID)
	syncFrom := func(ip string) {
		t.Helper()
		node, err := m.GetNode(n.ID)
		if err != nil || node == nil {
			t.Fatalf("get node: %v", err)
		}
		m.NoteNodeSeenIP(node, ip, token)
	}
	syncFrom("127.0.0.1")
	syncFrom("invalid")
	if got := m.TrustedNodeIPs(); len(got) != 0 {
		t.Fatalf("unexpected trust before sync: %v", got)
	}
	const first, next, v6 = "198.51.100.8", "198.51.100.9", "2001:db8::7"
	syncFrom(first)
	if !m.Trusted(first) {
		t.Fatal("domain node source not trusted")
	}
	syncFrom(v6)
	syncFrom("::ffff:" + next)
	if m.Trusted(first) || !m.Trusted(next) || !m.Trusted(v6) {
		t.Fatalf("expected latest address per family: %v", m.TrustedNodeIPs())
	}
	restarted := &Manager{store: m.store}
	restarted.ApplyPolicyBlocksAtBoot()
	if !restarted.Trusted(next) || !restarted.Trusted(v6) {
		t.Fatal("sync addresses lost on restart")
	}
	if err := m.SetNodeEnabled(n.ID, false); err != nil {
		t.Fatal(err)
	}
	syncFrom(first)
	if len(m.TrustedNodeIPs()) != 0 {
		t.Fatal("disabled node still trusted")
	}
	if err := m.SetNodeEnabled(n.ID, true); err != nil {
		t.Fatal(err)
	}
	if m.Trusted(first) || !m.Trusted(next) {
		t.Fatal("disabled sync replaced the last active address")
	}
	stale, err := m.GetNode(n.ID)
	if err != nil || stale == nil {
		t.Fatalf("get node: %v", err)
	}
	if _, err := m.RegenJoinToken(n.ID); err != nil {
		t.Fatal(err)
	}
	m.NoteNodeSeenIP(stale, first, token)
	if ips := m.TrustedNodeIPs(); len(ips) != 0 {
		t.Fatalf("revoked installation retained trust: %v", ips)
	}
	token = joinTestNode(t, m, n.ID)
	syncFrom(next)
	if !m.Trusted(next) {
		t.Fatal("new installation not trusted")
	}
	joinTestNode(t, m, n.ID)
	if m.Trusted(next) {
		t.Fatal("rejoin retained previous installation address")
	}
}
