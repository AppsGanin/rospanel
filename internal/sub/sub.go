// Package sub builds the per-user subscription: the machine payload consumed by
// VPN clients and the human-facing page (QR + one-tap import buttons).
package sub

import (
	"bytes"
	"compress/zlib"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"net"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/AppsGanin/rospanel/internal/awg"
	"github.com/AppsGanin/rospanel/internal/extsub"
	"github.com/AppsGanin/rospanel/internal/i18n"
	"github.com/AppsGanin/rospanel/internal/link"
	"github.com/AppsGanin/rospanel/internal/model"
)

// ShareLinks returns one server's links for a user, in client-import order: the
// enabled built-in lanes first, then each custom inbound in its display order.
// Protocols switched off in the Connections panel are omitted.
func ShareLinks(u model.User, srv Server) []string {
	return shareLinks(u, srv, linkForms{naive: link.Naive, mieru: true, anytls: true, trusttunnel: link.TrustTunnel, vlessEnc: true})
}

// linkForms are the per-client link forms of the lanes not every client reads; a nil
// form leaves the lane out of the list.
type linkForms struct {
	naive  func(model.User, *model.Settings) string
	awg    func(model.User, *model.Settings) string
	mieru  bool // the client imports mierus:// (MieruLinkFor)
	anytls bool // the client imports anytls:// (AnyTLSLinkFor)
	// trusttunnel: the tt:// form the client imports (trustTunnelLinkFor)
	trusttunnel func(model.User, *model.Settings) string
	// vlessEnc: the client hands a vless:// link's encryption to a core that speaks it
	// (VLESSEncLinkFor); without it a VLESS Encryption inbound is left out, as a client
	// dropping the parameter would only show an entry that never connects.
	vlessEnc bool
	// dropPinned leaves out a custom inbound that pins the certificate under a borrowed
	// SNI (PinCert) for a client that cannot check that pin: without the pin, nothing
	// verifies the borrowed name. nil keeps them all.
	dropPinned func(model.Inbound) bool
}

// shareLinks is ShareLinks with the given forms of the client-dependent lanes.
func shareLinks(u model.User, srv Server, f linkForms) []string {
	set := srv.Set
	links := make([]string, 0, 3+len(srv.Custom))
	if set.VLESSEnabled && srv.allowsBuiltin(model.LaneVLESS) {
		links = append(links, link.VLESS(u, set))
	}
	if set.XHTTPOn() && srv.allowsBuiltin(model.LaneXHTTP) {
		links = append(links, link.XHTTP(u, set))
	}
	// A REALITY lane with no public key cannot be dialled: the key is what the client
	// authenticates the handshake with, and the panel mints it when the lane is first
	// switched on. A node added before its keys landed would otherwise hand out a link
	// with an empty pbk — one that fails with no message a user could act on.
	if set.RealityEnabled && set.RealityPublicKey != "" && srv.allowsBuiltin(model.LaneReality) {
		links = append(links, link.Reality(u, set))
	}
	if set.HysteriaEnabled && srv.allowsBuiltin(model.LaneHysteria) {
		links = append(links, link.Hysteria2(u, set))
	}
	if f.naive != nil && link.NaiveOn(set) && srv.allowsBuiltin(model.LaneNaive) {
		links = append(links, f.naive(u, set))
	}
	if f.anytls && link.AnyTLSOn(set) && srv.allowsBuiltin(model.LaneAnyTLS) {
		links = append(links, link.AnyTLS(u, set))
	}
	if f.mieru && link.MieruOn(set) && srv.allowsBuiltin(model.LaneMieru) {
		links = append(links, link.Mieru(u, set))
	}
	if f.trusttunnel != nil && link.TrustTunnelOn(set) && srv.allowsBuiltin(model.LaneTrustTunnel) {
		links = append(links, f.trusttunnel(u, set))
	}
	if f.awg != nil && set.AWGEnabled && set.AWGPort != 0 && set.AWGPublicKey != "" && srv.allowsBuiltin(model.LaneAWG) {
		if l := f.awg(u, set); l != "" {
			links = append(links, l)
		}
	}
	for _, in := range srv.Custom {
		if !srv.allowsInbound(in.ID) || in.Opts.EncMode != "" && !f.vlessEnc ||
			in.Opts.PinCert && f.dropPinned != nil && f.dropPinned(in) {
			continue
		}
		if l := link.Custom(u, in, set); l != "" {
			links = append(links, l)
		}
	}
	for _, r := range srv.relayEntries(u) {
		links = append(links, r.link(set))
	}
	// External servers go last and as received: the link is theirs, the label is
	// theirs, only the choice of who gets it is ours.
	for _, e := range srv.externalEndpoints() {
		links = append(links, e.Link)
	}
	return links
}

// ShareLinksAll concatenates the links for a user across every server — the local
// one plus each enabled node — so a subscription carries one entry per lane × server.
// Each settings clone carries its own host/ports/keys and a NodeLabel that
// disambiguates the links.
func ShareLinksAll(u model.User, servers []Server) []string {
	return ShareLinksFor(u, servers, "")
}

// ShareLinksFor is ShareLinksAll for the client that asked. The NaiveProxy link goes only
// to clients known to import it (NaiveLinkFor): the others — Happ, v2RayTun, V2Box,
// Streisand, v2rayNG, INCY — have no NaiveProxy, and how each treats a line it cannot
// read is not documented for all of them, so none is risked.
func ShareLinksFor(u model.User, servers []Server, userAgent string) []string {
	return ShareLinksRule(u, servers, userAgent, nil)
}

// ShareLinksRule is ShareLinksFor with a response rule's overrides (servers already
// passed through Overrides.Apply).
func ShareLinksRule(u model.User, servers []Server, userAgent string, o Overrides) []string {
	links := shareLinksRule(u, servers, userAgent, o, dropPinnedFor(userAgent))
	switch {
	case HiddifyLinkList(userAgent):
		return hiddifyLinks(links)
	case NyameBoxLinkList(userAgent):
		return nyameBoxLinks(links)
	}
	return links
}

// shareLinksRule is ShareLinksRule before the rewrites for a client's own link parser
// (Hiddify, NyameBox): the Xray form, which the Xray JSON profile is built from.
func shareLinksRule(u model.User, servers []Server, userAgent string, o Overrides, dropPinned func(model.Inbound) bool) []string {
	f := o.links(linkForms{naive: NaiveLinkFor(userAgent), mieru: MieruLinkFor(userAgent), awg: awgLinkFor(userAgent),
		anytls: AnyTLSLinkFor(userAgent), trusttunnel: trustTunnelLinkFor(userAgent), vlessEnc: VLESSEncLinkFor(userAgent),
		dropPinned: dropPinned})
	var links []string
	for _, srv := range servers {
		links = append(links, shareLinks(u, srv, f)...)
	}
	return links
}

// dropPinnedFor is which PinCert custom inbounds a client is not handed (linkForms):
// Hiddify's hysteria2 reads no pin, NyameBox before 5.11.28.7 reads none at all.
func dropPinnedFor(userAgent string) func(model.Inbound) bool {
	switch {
	case HiddifyLinkList(userAgent):
		return func(in model.Inbound) bool { return in.Protocol == model.InbHysteria }
	case NyameBoxLinkList(userAgent):
		return func(model.Inbound) bool { return true }
	}
	return nil
}

// NaiveLinkFor is the NaiveProxy link form a subscription client imports, or nil for a
// client that has none — checked against each client's own parser:
//
//   - Shadowrocket: its HTTP2 (NaiveProxy) type, http2://base64(…) — link.NaiveShadowrocket;
//   - Throne (from 1.1.2, sing-box core) and Throne for Android (from 2.0.0): naive+https://
//     with uot=1, which it reads, so UDP rides the tunnel — link.NaiveUoT;
//   - Hiddify on the link list (HiddifyLinkList): naive+https://;
//   - v2rayN from 7.20.0 (sing-box core), Karing, Exclave and NekoBox (with their naive plugin):
//     naive+https:// — NekoBox when it asks for links (?format=), its User-Agent otherwise
//     getting the Clash profile, which has no NaiveProxy.
//
// An empty User-Agent is a hand-made request, which gets the universal form.
func NaiveLinkFor(userAgent string) func(model.User, *model.Settings) string {
	ua := strings.ToLower(userAgent)
	if m := throneUA.FindStringSubmatch(userAgent); m != nil {
		if versionAtLeast(m[1:], 1, 1, 2) {
			return link.NaiveUoT
		}
		return nil
	}
	if m := throneAndroidUA.FindStringSubmatch(userAgent); m != nil {
		if versionAtLeast(m[1:], 2, 0, 0) {
			return link.NaiveUoT
		}
		return nil
	}
	if m := v2raynUA.FindStringSubmatch(userAgent); m != nil {
		if versionAtLeast(m[1:], 7, 20, 0) {
			return link.Naive
		}
		return nil
	}
	if HiddifyLinkList(userAgent) {
		return link.Naive
	}
	if NyameBoxLinkList(userAgent) {
		return link.NaiveUoT // its naive reads uot
	}
	switch {
	case ua == "":
		return link.Naive
	case strings.Contains(ua, "shadowrocket"):
		return link.NaiveShadowrocket
	case strings.Contains(ua, "karing"), strings.HasPrefix(ua, "exclave/"),
		strings.HasPrefix(ua, "nekobox/"):
		return link.Naive
	}
	return nil
}

// Base64Payload is the universal v2ray-style subscription body: the links joined
// by newlines, base64-encoded. Consumed by v2rayNG, Hiddify, Streisand, NekoBox,
// Shadowrocket, etc.
func Base64Payload(links []string) string {
	return base64.StdEncoding.EncodeToString([]byte(strings.Join(links, "\n")))
}

// URL is the public subscription URL for a token (always https on the host).
func URL(set *model.Settings, token string) string {
	return "https://" + model.URLHost(set.Host) + "/" + set.SubPathOr() + "/" + token
}

// DeepLink is one "open in client" button. Href is template.URL so html/template
// keeps the custom client schemes (happ://, v2rayng://, …) instead of sanitizing
// them to "#ZgotmplZ". Platform notes which OS the client targets.
type DeepLink struct {
	Key      string // stable id the operator's order (model.Settings.SubApps) names
	Label    string
	Platform string
	Href     template.URL
}

// DeepLinks builds best-effort import deep-links for the popular clients, in the
// operator's order with the apps they switched off left out (model.Settings.SubApps;
// empty = every app, most popular first). Schemes drift across client releases —
// verify periodically.
//
// happCrypt hands Happ the subscription as an encrypted happ://crypt4/ link, which
// it adds without showing the address. Should encrypting fail — it cannot for any
// address this panel builds — the button falls back to the plain link rather than
// disappearing: the page is how a user gets connected at all.
func DeepLinks(subURL string, lang i18n.Lang, set *model.Settings) []DeepLink {
	return ApplyAppOrder(appCatalog(subURL, lang, set), set.SubApps)
}

// appCatalog is every client the page knows — the stock ones, then the operator's
// own — in the stock order, none left out.
func appCatalog(subURL string, lang i18n.Lang, set *model.Settings) []DeepLink {
	enc := url.QueryEscape(subURL)
	// Only the generic platform blurbs are translated; the OS names below are
	// proper nouns and read the same in every language.
	all := i18n.T(lang, "sub.allPlatforms")
	allTV := i18n.T(lang, "sub.allPlusTV")
	// Shadowrocket's sub:// URI carries the subscription URL base64-encoded (NOT
	// percent-encoded) — feeding it a %-escaped URL makes it fail with "invalid URL".
	subB64 := base64.StdEncoding.EncodeToString([]byte(subURL))
	happ := "happ://add/" + subURL
	if set.SubHappCrypt && subURL != "" {
		if l, err := extsub.EncryptHapp(subURL); err == nil {
			happ = l
		}
	}
	cat := []DeepLink{
		{"happ", "Happ", allTV, template.URL(happ)},
		{"incy", "INCY", allTV, template.URL("incy://import/" + subURL)},
		{"v2raytun", "v2RayTun", allTV, template.URL("v2raytun://import/" + subURL)},
		{"hiddify", "Hiddify", all, template.URL("hiddify://import/" + subURL)},
		// Karing sends its x-hwid header only when told to; xhwid=true turns that on
		// at import, so the HWID limit sees the device from the first fetch.
		{"karing", "Karing", allTV, template.URL("karing://install-config?url=" + enc + "&xhwid=true")},
		{"singbox", "sing-box", all, template.URL("sing-box://import-remote-profile?url=" + enc)},
		{"clash", "Clash Meta / Mihomo", "Windows · macOS · Linux · Android", template.URL("clash://install-config?url=" + enc)},
		{"v2box", "V2Box", "iOS · macOS · Android", template.URL("v2box://install-sub?url=" + enc)},
		{"v2rayng", "v2rayNG", "Android", template.URL("v2rayng://install-sub?url=" + enc)},
		{"nekobox", "NekoBox", "Android", template.URL("sn://subscription?url=" + enc)},
		{"streisand", "Streisand", "iOS · macOS · tvOS", template.URL("streisand://import/" + subURL)},
		{"shadowrocket", "Shadowrocket", "iOS · macOS · tvOS", template.URL("shadowrocket://add/sub://" + subB64)},
		{"ghostlane", "Ghostlane", all, template.URL("ghostlane://add/" + subURL)},
	}
	fill := strings.NewReplacer("{url_enc}", enc, "{url_b64}", subB64, "{url}", subURL)
	for _, c := range set.SubCustomApps {
		// Validated on save (model.ValidSubCustomAppLink); the check here keeps a row
		// written some other way from ever reaching an href.
		if !model.ValidSubCustomAppLink(c.Link) {
			continue
		}
		cat = append(cat, DeepLink{CustomAppKey(c.ID), c.Name, c.Platforms, template.URL(fill.Replace(c.Link))}) //nolint:gosec // scheme checked above
	}
	return cat
}

// HasApp reports whether key names a client the page knows, stock or the
// operator's own.
func HasApp(set *model.Settings, key string) bool {
	for _, d := range appCatalog("", i18n.RU, set) {
		if d.Key == key {
			return true
		}
	}
	return false
}

// CustomAppKey is an operator's client's key in model.Settings.SubApps.
func CustomAppKey(id string) string { return "x" + id }

// AppPref is one client in the operator's list: its key and whether the page
// offers it. Custom marks one of the operator's own, which carries its platforms
// and link template too; a new one comes in with no key and is given one on save.
type AppPref struct {
	Key       string `json:"key"`
	Label     string `json:"label"`
	On        bool   `json:"on"`
	Custom    bool   `json:"custom,omitempty"`
	Platforms string `json:"platforms,omitempty"`
	Link      string `json:"link,omitempty"`
	// Links are the client's download buttons per platform (AppLinks).
	Links map[string][]model.SubAppLink `json:"links"`
}

// ParseAppOrder reads model.Settings.SubApps: keys separated by commas, in the
// order the page shows them, a leading "-" marking an app switched off. Unknown
// keys and repeats are dropped; an app the list does not name (one added in a later
// release, or a client of the operator's added since) follows the named ones, on.
func ParseAppOrder(set *model.Settings) []AppPref {
	prefs := parseAppOrder(appCatalog("", i18n.RU, set), set.SubApps)
	custom := make(map[string]model.SubCustomApp, len(set.SubCustomApps))
	for _, c := range set.SubCustomApps {
		custom[CustomAppKey(c.ID)] = c
	}
	for i, p := range prefs {
		if c, ok := custom[p.Key]; ok {
			prefs[i].Custom, prefs[i].Platforms, prefs[i].Link = true, c.Platforms, c.Link
		}
		prefs[i].Links = AppLinks(i18n.RU, set, p.Key)
	}
	return prefs
}

func parseAppOrder(cat []DeepLink, spec string) []AppPref {
	label := make(map[string]string, len(cat))
	for _, d := range cat {
		label[d.Key] = d.Label
	}
	seen := map[string]bool{}
	out := make([]AppPref, 0, len(cat))
	for _, f := range strings.Split(spec, ",") {
		f = strings.TrimSpace(f)
		on := !strings.HasPrefix(f, "-")
		f = strings.TrimPrefix(f, "-")
		if _, ok := label[f]; !ok || seen[f] {
			continue
		}
		seen[f] = true
		out = append(out, AppPref{Key: f, Label: label[f], On: on})
	}
	for _, d := range cat {
		if !seen[d.Key] {
			out = append(out, AppPref{Key: d.Key, Label: d.Label, On: true})
		}
	}
	return out
}

// SetAppOrder writes the operator's list into set: the order and on/off into
// SubApps, the operator's own clients into SubCustomApps, each client's download
// buttons into SubAppLinks (untouched stock ones are not stored, so they follow the
// release and Happ's keep each visitor's language). A custom client keeps
// its key when it already had one in set and gets a fresh one otherwise. The
// error names the field the operator got wrong.
func SetAppOrder(set *model.Settings, prefs []AppPref) error {
	had := map[string]bool{}
	for _, c := range set.SubCustomApps {
		had[CustomAppKey(c.ID)] = true
	}
	var custom []model.SubCustomApp
	order := make([]AppPref, 0, len(prefs))
	appLinks := map[string]map[string][]model.SubAppLink{}
	// links files a client's buttons under its final key once that is known.
	links := func(key, name string, in map[string][]model.SubAppLink) error {
		if in == nil {
			return nil
		}
		clean, err := cleanAppLinks(name, in)
		if err != nil {
			return err
		}
		stock := StockAppLinks(i18n.RU, key)
		if reflect.DeepEqual(clean, stock) {
			return nil
		}
		if len(clean) > 0 || len(stock) > 0 { // a stock client emptied is "none", not "stock"
			appLinks[key] = clean
		}
		return nil
	}
	for _, p := range prefs {
		if !p.Custom {
			if err := links(p.Key, p.Key, p.Links); err != nil {
				return err
			}
			order = append(order, p)
			continue
		}
		name, plat, link := strings.TrimSpace(p.Label), strings.TrimSpace(p.Platforms), strings.TrimSpace(p.Link)
		if name == "" || utf8.RuneCountInString(name) > 40 || strings.ContainsAny(name, "\r\n") {
			return fmt.Errorf("sub_apps: a client needs a name of up to 40 characters")
		}
		if utf8.RuneCountInString(plat) > 80 || strings.ContainsAny(plat, "\r\n") {
			return fmt.Errorf("sub_apps: %s: platforms up to 80 characters", name)
		}
		if !model.ValidSubCustomAppLink(link) {
			return fmt.Errorf("sub_apps: %s: the link needs its own scheme (myapp://…) and {url}, {url_enc} or {url_b64}", name)
		}
		if len(custom) == model.SubCustomAppMax {
			return fmt.Errorf("sub_apps: at most %d clients of your own", model.SubCustomAppMax)
		}
		id := strings.TrimPrefix(p.Key, "x")
		if !had[p.Key] || !strings.HasPrefix(p.Key, "x") {
			id = newCustomAppID()
		}
		had[CustomAppKey(id)] = false // a repeated key gets a fresh one next time round
		if err := links(CustomAppKey(id), name, p.Links); err != nil {
			return err
		}
		custom = append(custom, model.SubCustomApp{ID: id, Name: name, Platforms: plat, Link: link})
		order = append(order, AppPref{Key: CustomAppKey(id), On: p.On})
	}
	set.SubCustomApps = custom
	// Only the clients the list still has; a pref sent without links keeps its own.
	known := map[string]bool{}
	for _, d := range appCatalog("", i18n.RU, set) {
		known[d.Key] = true
	}
	for _, p := range prefs {
		if p.Links == nil && p.Key != "" {
			if l, ok := set.SubAppLinks[p.Key]; ok {
				appLinks[p.Key] = l
			}
		}
	}
	for k := range appLinks {
		if !known[k] {
			delete(appLinks, k)
		}
	}
	if len(appLinks) == 0 {
		appLinks = nil
	}
	set.SubAppLinks = appLinks
	set.SubApps = joinAppOrder(parseAppOrder(appCatalog("", i18n.RU, set), joinAppOrder(order)))
	return nil
}

func newCustomAppID() string {
	var b [5]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func joinAppOrder(prefs []AppPref) string {
	parts := make([]string, 0, len(prefs))
	for _, p := range prefs {
		if p.On {
			parts = append(parts, p.Key)
		} else {
			parts = append(parts, "-"+p.Key)
		}
	}
	return strings.Join(parts, ",")
}

// ApplyAppOrder sorts the catalog by the operator's order and drops the apps
// switched off. An empty spec keeps the catalog as it is.
func ApplyAppOrder(cat []DeepLink, spec string) []DeepLink {
	if strings.TrimSpace(spec) == "" {
		return cat
	}
	byKey := make(map[string]DeepLink, len(cat))
	for _, d := range cat {
		byKey[d.Key] = d
	}
	out := make([]DeepLink, 0, len(cat))
	for _, p := range parseAppOrder(cat, spec) {
		if p.On {
			out = append(out, byKey[p.Key])
		}
	}
	return out
}

// HappLink is the user's subscription as an encrypted happ://crypt4/ link, or ""
// when the operator has not switched encrypted Happ links on.
func HappLink(set *model.Settings, token string) (string, error) {
	if !set.SubHappCrypt {
		return "", nil
	}
	return extsub.EncryptHapp(URL(set, token))
}

// AWGConfURL is where a user downloads their AmneziaWG config for one server
// (0 = the master): <sub>/awg/<id>.conf; the QR of the same text is <id>.png.
func AWGConfURL(set *model.Settings, token string, serverID int64) string {
	return fmt.Sprintf("%s/awg/%d.conf", URL(set, token), serverID)
}

// AWGFileName is the config's file name — the Amnezia apps show it as the
// tunnel's name, so it is the server's label with everything a file system or a
// header would object to replaced.
func AWGFileName(set *model.Settings) string {
	// No user: this is a file name, not a connection name. A name carrying per-user
	// variables renders them as NameUnknown here, which the sanitiser below drops —
	// the right answer, since a downloaded file should not be stamped with somebody's
	// remaining quota at the moment they clicked.
	return confFileName(set.ProtoLabel(model.ProtoAWG), "amneziawg")
}

// TurnConfURL is where a user downloads their WireGuard config for one WireGuard inbound
// behind a TURN relay: <sub>/wg/<inbound id>.conf; the QR of the same text is <id>.png.
// Keyed by the inbound rather than the server, since one server may have several.
func TurnConfURL(set *model.Settings, token string, inboundID int64) string {
	return fmt.Sprintf("%s/wg/%d.conf", URL(set, token), inboundID)
}

// TurnFileName is a WireGuard inbound's config file name, from its label as AWGFileName
// makes one from the lane's.
func TurnFileName(in model.Inbound, set *model.Settings) string {
	return confFileName(link.CustomLabel(in, set), "wireguard")
}

// confFileName makes a tunnel's config file name from its label.
func confFileName(label, fallback string) string {
	var b strings.Builder
	for _, r := range label {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		case r == ' ', r == '·', r == '.':
			b.WriteRune('-')
		}
	}
	name := strings.Trim(b.String(), "-")
	if name == "" {
		name = fallback
	}
	if len(name) > 15 { // wg interface names are 15 bytes; the apps derive one from the file
		name = name[:15]
	}
	return name + ".conf"
}

// TurnImportLink is the connection link the VK Turn Proxy app for iOS imports
// (anton48/vk-turn-proxy-ios): vkturnproxy://import?data=<base64url of a JSON
// {"version":1,"type":"connection","settings":{…}}>, tapped or pasted from the
// clipboard. It carries everything the app's server entry needs — the user's WireGuard
// key and tunnel address, the inbound's public key, the relay's address, the masking
// key and the call link — so nothing is typed by hand. "" when the user has no tunnel
// identity yet or the inbound no masking key.
//
// The mode is the app's SRTP-WRAP-S, its name for Free Turn Proxy's masked wire, which is
// what the panel's relay serves unshaped. The mode switches are all spelled out: the
// app applies them as a set, and one left out keeps whatever mode the device was in.
func TurnImportLink(u model.User, s *model.Settings, in model.Inbound) string {
	key, slot := u.AWGIdentity()
	addr, ok := awg.ClientAddr(slot)
	if !ok || key == "" || in.Opts.WGPublicKey == "" || in.Opts.TurnMaskKey == "" {
		return ""
	}
	settings := map[string]any{
		"serverName":    link.CustomLabel(in, s),
		"privateKey":    key,
		"peerPublicKey": in.Opts.WGPublicKey,
		// Present though empty: the app's builds before 134 refuse a link without it,
		// and an empty key is WireGuard's "no preshared key".
		"presharedKey":  "",
		"tunnelAddress": addr.String() + "/32",
		"dnsServers":    awg.TunnelDNS(s),
		// Empty keeps the call link the app already has.
		"vkLink":      in.Opts.TurnLink,
		"peerAddress": net.JoinHostPort(s.Host, strconv.Itoa(in.Port)),
		"useDTLS":     true,
		"useSrtp":     false,
		"useWrap":     false,
		"useWrapA":    false,
		"useWrapS":    true,
		"wrapKeyHex":  in.Opts.TurnMaskKey,
		"obfProfile":  model.TurnMaskProfile,
		"useUDP":      false,
	}
	raw, err := json.Marshal(map[string]any{"version": 1, "type": "connection", "settings": settings})
	if err != nil {
		return ""
	}
	return "vkturnproxy://import?data=" + base64.RawURLEncoding.EncodeToString(raw)
}

// FreeTurnImportLink is Free Turn Proxy's share link (samosvalishe/free-turn-proxy,
// docs/uri.md): freeturn://<base64url of a version-1 JSON>. Its Android app imports it
// whole — the WireGuard config it carries included — and so does VK Turn Proxy on iOS;
// the command-line client takes it in place of its flags. "" when the user has no tunnel
// identity yet or the inbound no masking key.
func FreeTurnImportLink(u model.User, s *model.Settings, in model.Inbound, conf string) string {
	if conf == "" || in.Opts.TurnMaskKey == "" {
		return ""
	}
	payload := struct {
		V        int    `json:"v"`
		Provider string `json:"provider"`
		Peer     string `json:"peer"`
		Obf      string `json:"obf"`
		Key      string `json:"key"`
		Name     string `json:"name,omitempty"`
		VK       string `json:"vk,omitempty"` // the Android app's field for the call link
		WG       string `json:"wg"`
	}{
		V:        1,
		Provider: "vk",
		Peer:     net.JoinHostPort(s.Host, strconv.Itoa(in.Port)),
		Obf:      model.TurnMaskProfile,
		Key:      in.Opts.TurnMaskKey,
		Name:     link.CustomLabel(in, s),
		VK:       in.Opts.TurnLink,
		WG:       conf,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	return "freeturn://" + base64.RawURLEncoding.EncodeToString(raw)
}

// TurnClientConf is the WireGuard config of one user for one WireGuard inbound: the
// tunnel pointed at the TURN client on the same device, which carries it to the relay.
// It is the file the subscription serves and what the freeturn:// link carries. "" for
// a user with no tunnel identity yet.
func TurnClientConf(u model.User, s *model.Settings, in model.Inbound) string {
	key, slot := u.AWGIdentity()
	addr, ok := awg.ClientAddr(slot)
	if !ok || key == "" || in.Opts.WGPublicKey == "" {
		return ""
	}
	return awg.ClientConfig{
		PrivateKey:      key,
		Address:         addr,
		DNS:             awg.TunnelDNS(s),
		MTU:             TurnMTU,
		ServerPublicKey: in.Opts.WGPublicKey,
		Endpoint:        model.TurnClientListen,
	}.Render()
}

// WireGuardClientConf is the WireGuard config of one user for one plain WireGuard
// inbound: the tunnel pointed at the server's own address and the inbound's port, for any
// stock WireGuard client. "" for a user with no tunnel identity yet.
func WireGuardClientConf(u model.User, s *model.Settings, in model.Inbound) string {
	key, slot := u.AWGIdentity()
	addr, ok := awg.ClientAddr(slot)
	if !ok || key == "" || in.Opts.WGPublicKey == "" || in.Protocol != model.InbWireGuard {
		return ""
	}
	host, port := in.ClientEndpoint(s.Host)
	return awg.ClientConfig{
		PrivateKey:      key,
		Address:         addr,
		DNS:             awg.TunnelDNS(s),
		MTU:             WireGuardMTU,
		ServerPublicKey: in.Opts.WGPublicKey,
		Endpoint:        net.JoinHostPort(host, strconv.Itoa(port)),
	}.Render()
}

// WireGuardMTU is the tunnel MTU of a plain WireGuard inbound's client,
// matching the server end (xray.WireGuardMTU).
const WireGuardMTU = 1280

// TurnMTU is the tunnel MTU on the client end of a TURN lane: vk-turn-proxy and Free
// Turn Proxy both ask for 1280, their DTLS, mask and TURN framing riding inside the
// path MTU as well.
const TurnMTU = 1280

// WingsVImportLink is the link WINGS V imports as a VK TURN profile — the Android app
// (WINGS-N/WINGSV) and its desktop build for Windows and Linux (WINGS V DeX) alike:
// wingsv://<base64url of 0x12 ‖ zlib(protobuf wingsv.Config)>. The Config is the shape
// the app exports for one saved VK TURN profile — the Turn settings plus the WireGuard
// sub-config they carry — so an import needs nothing typed. "" for a user with no tunnel
// identity yet.
//
// WINGS V does not speak Free Turn Proxy's mask, so it reaches the relay unmasked, which
// the relay still serves and the call service shapes. Two settings are pinned because
// the app's defaults assume its own server fork: the session mode is MAINLINE
// (vk-turn-proxy's own protocol; "auto" and "mu" negotiate a session layer the panel's
// relay does not have) and WRAP is OFF (unset means PREFERRED). The WireGuard endpoint is
// the app's local TURN client, as in the .conf.
func WingsVImportLink(u model.User, s *model.Settings, in model.Inbound) string {
	key, slot := u.AWGIdentity()
	addr, ok := awg.ClientAddr(slot)
	priv, errPriv := base64.StdEncoding.DecodeString(key)
	pub, errPub := base64.StdEncoding.DecodeString(in.Opts.WGPublicKey)
	if !ok || errPriv != nil || errPub != nil || len(priv) != 32 || len(pub) != 32 {
		return ""
	}
	// Field numbers are wingsv.proto's (app/src/main/proto/wingsv.proto).
	const (
		configTypeVKTurnProfile = 10
		backendVKTurn           = 7
		sessionModeMainline     = 2
		tunnelModeWireGuard     = 1
		wrapModeOff             = 1
	)
	title := link.CustomLabel(in, s)
	endpoint := func(host string, port int) []byte {
		return pbVarint(pbBytes(nil, 1, []byte(host)), 2, uint64(port))
	}
	localHost, localPortStr, _ := net.SplitHostPort(model.TurnClientListen)
	localPort, _ := strconv.Atoi(localPortStr)
	local := endpoint(localHost, localPort)

	turn := pbBytes(nil, 1, endpoint(s.Host, in.Port))
	if in.Opts.TurnLink != "" {
		turn = pbBytes(turn, 2, []byte(in.Opts.TurnLink))
	}
	turn = pbBytes(turn, 6, local)
	turn = pbVarint(turn, 9, sessionModeMainline)
	turn = pbVarint(turn, 18, tunnelModeWireGuard)
	turn = pbVarint(turn, 19, wrapModeOff)
	turn = pbBytes(turn, 23, []byte(title))

	iface := pbBytes(nil, 1, priv)
	iface = pbBytes(iface, 2, []byte(addr.String()+"/32"))
	for _, d := range strings.Split(awg.TunnelDNS(s), ",") {
		if d = strings.TrimSpace(d); d != "" {
			iface = pbBytes(iface, 3, []byte(d))
		}
	}
	iface = pbVarint(iface, 4, TurnMTU)
	wg := pbBytes(nil, 1, iface)
	wg = pbBytes(wg, 2, pbBytes(nil, 1, pub))
	wg = pbBytes(wg, 3, local)
	wg = pbBytes(wg, 4, []byte(title))

	config := pbVarint(nil, 1, 1)
	config = pbVarint(config, 2, configTypeVKTurnProfile)
	config = pbBytes(config, 3, turn)
	config = pbBytes(config, 4, wg)
	config = pbVarint(config, 5, backendVKTurn)

	var z bytes.Buffer
	z.WriteByte(0x12) // the app's frame byte for zlib-deflated protobuf
	zw, err := zlib.NewWriterLevel(&z, zlib.BestCompression)
	if err != nil {
		return ""
	}
	if _, err := zw.Write(config); err != nil || zw.Close() != nil {
		return ""
	}
	return "wingsv://" + base64.RawURLEncoding.EncodeToString(z.Bytes())
}

// pbBytes appends a length-delimited protobuf field (a string, bytes or a message).
func pbBytes(b []byte, field int, v []byte) []byte {
	b = binary.AppendUvarint(b, uint64(field)<<3|2)
	b = binary.AppendUvarint(b, uint64(len(v)))
	return append(b, v...)
}

// pbVarint appends a varint protobuf field (an integer, enum or bool).
func pbVarint(b []byte, field int, v uint64) []byte {
	b = binary.AppendUvarint(b, uint64(field)<<3)
	return binary.AppendUvarint(b, v)
}
