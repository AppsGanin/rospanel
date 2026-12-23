package abuse

import (
	"os"
	"strings"
	"testing"

	"github.com/AppsGanin/rospanel/internal/model"
)

func TestIPMatchCIDRAndBoundaries(t *testing.T) {
	m := New()
	m.SetIP(CatBadIP, []string{"11.0.0.0/24", "192.0.3.5", "2001:db7::/32"})

	hit := []string{
		"11.0.0.0",    // network address
		"11.0.0.1",    //
		"11.0.0.255",  // broadcast / last in /24
		"192.0.3.5",   // single host
		"2001:db7::1", // inside v6 prefix
		"2001:db7:ffff:ffff::1",
	}
	for _, ip := range hit {
		if cat, ok := m.Match(ip); !ok || cat != CatBadIP {
			t.Errorf("Match(%q) = %q,%v — want badip,true", ip, cat, ok)
		}
	}

	miss := []string{
		"11.0.1.0", // just past the /24
		"10.255.255.255",
		"192.0.3.4", // adjacent to the single host
		"192.0.3.6",
		"2001:db9::1", // just past the v6 /32
		"8.8.8.8",
	}
	for _, ip := range miss {
		if cat, ok := m.Match(ip); ok {
			t.Errorf("Match(%q) matched %q — want no match", ip, cat)
		}
	}
}

// TestIPMatchMergesOverlaps: overlapping ranges must collapse so the binary search's
// "at most one covering range" assumption holds.
func TestIPMatchMergesOverlaps(t *testing.T) {
	m := New()
	m.SetIP(CatBadIP, []string{"1.0.0.0/24", "1.0.0.128/25", "1.0.0.200"})
	l := m.ipLists[CatBadIP]
	if len(l.ranges) != 1 {
		t.Fatalf("overlapping ranges not merged: %d ranges", len(l.ranges))
	}
	if _, ok := m.Match("1.0.0.250"); !ok {
		t.Fatal("address in the merged range should match")
	}
}

// TestIPMatchCategoriesCoexist: two IP categories in one matcher, each answering for
// its own ranges, with unlisted addresses missing both.
func TestIPMatchCategoriesCoexist(t *testing.T) {
	m := New()
	m.SetIP(CatCustom, []string{"198.51.100.0/24"})
	m.SetIP(CatBadIP, []string{"203.0.115.0/24"})

	if cat, _ := m.Match("198.51.100.9"); cat != CatCustom {
		t.Fatal("custom range broke")
	}
	if cat, _ := m.Match("203.0.115.9"); cat != CatBadIP {
		t.Fatal("feed range broke")
	}
	if _, ok := m.Match("8.8.8.8"); ok {
		t.Fatal("unlisted ip matched")
	}
}

func TestParseIPList(t *testing.T) {
	in := `# FireHOL-style header
; spamhaus-style comment

1.2.3.0/24
203.0.115.5
198.51.100.0/24 ; hijacked netblock
not-an-ip
10.0.0.0/8	# with tab comment
`
	got, err := ParseIPList(strings.NewReader(in))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	want := []string{"1.2.3.0/24", "203.0.115.5", "198.51.100.0/24", "10.0.0.0/8"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestNilMatcherIPInert(t *testing.T) {
	var m *Matcher
	if _, ok := m.Match("1.2.3.4"); ok {
		t.Fatal("nil matcher matched an IP")
	}
}

// TestRealFireholFeed loads the actual FireHOL level1 netset if it was fetched to
// /tmp, sanity-checking scale and that a well-known clean IP is absent.
func TestRealFireholFeed(t *testing.T) {
	f, err := os.Open("/tmp/firehol_level1.netset")
	if err != nil {
		t.Skip("no cached firehol feed")
	}
	defer f.Close()
	entries, err := ParseIPList(f)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	m := New()
	m.SetIP(CatBadIP, entries)
	t.Logf("firehol level1: %d entries, %d merged ranges", len(entries), len(m.ipLists[CatBadIP].ranges))
	if len(entries) < 100 {
		t.Skipf("feed too small (%d) — likely a failed download", len(entries))
	}
	// Cloudflare/Google DNS must never be on a "safe to block" list.
	for _, clean := range []string{"1.1.1.1", "8.8.8.8", "9.9.9.9"} {
		if cat, ok := m.Match(clean); ok {
			t.Errorf("FALSE POSITIVE: %s matched %q on FireHOL level1", clean, cat)
		}
	}
}

func TestReputationIgnoresSpecialDestinations(t *testing.T) {
	m := New()
	m.SetIP(CatBadIP, []string{"0.0.0.0/0", "::/0"})
	for _, ip := range []string{"172.23.10.130", "240.0.0.58", "::ffff:240.0.0.72", "10.0.0.1", "192.168.1.1", "100.64.1.1", "198.18.0.1", "198.18.0.101", "198.18.0.196", "198.19.255.255", "0.1.2.3", "127.0.0.1", "169.254.1.1", "224.0.0.1", "192.0.2.1", "::1", "fc00::1", "fe80::1", "ff02::1", "2001:db8::1"} {
		if cat, ok := m.Match(ip); ok {
			t.Errorf("%s matched %s", ip, cat)
		}
	}
	for _, ip := range []string{"172.32.0.1", "198.20.0.1", "::ffff:8.8.8.8", "2606:4700:4700::1111"} {
		if cat, _ := m.Match(ip); cat != CatBadIP {
			t.Errorf("%s missed", ip)
		}
	}
	m.SetIP(CatCustom, []string{"172.23.10.0/24"})
	if cat, _ := m.Match("172.23.10.130"); cat != CatCustom {
		t.Fatal("custom rule ignored")
	}
}

// TestNetAPIFeed: the NetAPI list is one address per line, with an optional '#'
// header, and sits in its own category after FireHOL.
func TestNetAPIFeed(t *testing.T) {
	const feed = "# NetAPI.com - compromised IPs\n1.0.211.194\n1.0.211.9\n\n203.0.115.5\n10.1.2.3\n"
	entries, err := ParseIPList(strings.NewReader(feed))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(entries) != 4 {
		t.Fatalf("got %v, want 4 addresses", entries)
	}

	m := New()
	m.SetIP(CatBadIP, []string{"203.0.115.0/24"})
	m.SetIP(CatNetAPI, entries)

	if cat, ok := m.Match("1.0.211.194"); !ok || cat != CatNetAPI {
		t.Fatalf("netapi address: got %q,%v", cat, ok)
	}
	if _, ok := m.Match("1.0.211.195"); ok {
		t.Fatal("neighbour of a listed address matched")
	}
	// Listed by both: FireHOL answers first, so existing rows keep their category.
	if cat, _ := m.Match("203.0.115.5"); cat != CatBadIP {
		t.Fatalf("overlap: got %q, want badip", cat)
	}
	// Private space is never a reputation hit, whichever feed carries it.
	if cat, ok := m.Match("10.1.2.3"); ok {
		t.Fatalf("private address matched %q", cat)
	}
	// An operator entry still beats both.
	m.SetIP(CatCustom, []string{"1.0.211.194"})
	if cat, _ := m.Match("1.0.211.194"); cat != CatCustom {
		t.Fatalf("custom: got %q", cat)
	}
}

// TestEveryFeedHasASettingsSwitch: a feed whose category is missing from the model
// catalog could never be enabled, because the enabled set is built from the catalog.
func TestEveryFeedHasASettingsSwitch(t *testing.T) {
	inCatalog := map[string]bool{}
	for _, c := range model.AbuseCategoryCatalog {
		inCatalog[c.Key] = true
	}
	for _, f := range Feeds {
		if !inCatalog[string(f.Category)] {
			t.Errorf("feed %q has no entry in model.AbuseCategoryCatalog", f.Category)
		}
	}
}
