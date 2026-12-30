package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/AppsGanin/rospanel/internal/actor"
	"github.com/AppsGanin/rospanel/internal/branding"
	"github.com/AppsGanin/rospanel/internal/core"
	"github.com/AppsGanin/rospanel/internal/i18n"
	"github.com/AppsGanin/rospanel/internal/link"
	"github.com/AppsGanin/rospanel/internal/model"
	"github.com/AppsGanin/rospanel/internal/payments"
	"github.com/AppsGanin/rospanel/internal/plugin"
	"github.com/AppsGanin/rospanel/internal/sub"
	"github.com/AppsGanin/rospanel/internal/telegram"
	qrcode "github.com/skip2/go-qrcode"
)

// subActorCtx marks the request as the VPN user acting on their own account, so the
// audit log distinguishes self-service (cancelling a plan, paying from the
// subscription page) from an admin doing it for them. The sub token already
// authenticated them.
func subActorCtx(r *http.Request, u model.User) context.Context {
	return actor.With(r.Context(), actor.UserSelf(u.Name))
}

// handleSub serves the public subscription surface at /sub/<token>[/page|/qr.png].
// An invalid/unknown token falls through to the decoy — indistinguishable from a
// normal site's 404, so the surface never confirms a token's (non)existence.
func handleSub(rt *Router, w http.ResponseWriter, r *http.Request, rest string) {
	parts := strings.SplitN(strings.TrimPrefix(rest, "/"), "/", 2)
	token := parts[0]
	leaf := ""
	if len(parts) == 2 {
		leaf = parts[1]
	}

	if set, err := rt.mgr.Store().GetSettings(); err == nil && sub.IsMiniAppPath(set, token) {
		handleMiniApp(rt, w, r, leaf)
		return
	} else if err == nil && sub.IsLegalPath(set, token) {
		rt.serveLegal(w, r, set, leaf)
		return
	}
	u, err := rt.mgr.Store().GetUserBySubToken(token)
	if err != nil {
		rt.currentDecoy().ServeHTTP(w, r)
		return
	}
	set, err := rt.mgr.Store().GetSettings()
	if err != nil {
		// Never surface an internal error on the public subscription surface — a
		// real static site wouldn't 500 with a JSON body, which would confirm the
		// panel is here and leak the error text. Fall through to the decoy instead.
		rt.currentDecoy().ServeHTTP(w, r)
		return
	}
	rt.applyTLSHints(set)

	switch leaf {
	case "":
		// A real browser (Accept: text/html) gets the human page; a proxy client
		// gets the machine payload. An explicit ?format= forces the machine payload
		// even from a browser — that's how the page's own "download Clash config"
		// button fetches YAML from this very URL instead of re-rendering the page.
		if isBrowser(r) && r.URL.Query().Get("format") == "" {
			// The operator draws the page on their own site: the browser goes there,
			// while apps keep fetching the subscription from this very address.
			// An operator's signed preview link (from the user card) opens the
			// panel's own page instead.
			// One that points back at this panel under the name it was reached by
			// (an IP, another domain) is not followed: it would redirect forever.
			if to := set.SubPageRedirect(u.SubToken); to != "" &&
				!validSubPreview(u.SubToken, r.URL.Query().Get("preview"), time.Now()) &&
				!model.SubPageLoops(set.SubPageURL, r.Host, set.SubPathOr()) {
				w.Header().Set("Cache-Control", "no-store")
				http.Redirect(w, r, to, http.StatusFound)
				return
			}
			// The page switched off: a browser gets what any unknown path gets.
			if !set.SubPageEnabled {
				rt.currentDecoy().ServeHTTP(w, r)
				return
			}
			lang := i18n.FromAcceptLanguage(r.Header.Get("Accept-Language"))
			access := rt.buildAccess(r, *u, set)
			pick, _ := strconv.ParseInt(r.URL.Query().Get("k"), 10, 64)
			if err := rt.servePage(w, *u, set, access, lang, clientIP(r), pick); err != nil {
				// Render errors keep the masquerade; an access read that failed is a
				// different thing and must not look like a successful, empty answer.
				if errors.Is(err, errSubUnavailable) {
					rt.subUnavailable(w, u.ID, err)
				} else {
					rt.currentDecoy().ServeHTTP(w, r)
				}
			}
			return
		}
		// Operator response rules first — before the device cap and before format
		// detection. A rule can force a format for a specific client/OS/version, or
		// block it (served the decoy, so a scraper learns nothing). Blocking here, ahead
		// of admitDevice, means a refused client never takes a device slot. No matching
		// rule falls through to the User-Agent detection below.
		// A rule may also only change protocols ("auto" keeps the detected format).
		rule, _ := model.MatchSubRule(set.SubRules, subRuleInput(r))
		if rule != nil && rule.Action == model.SubActionBlock {
			rt.currentDecoy().ServeHTTP(w, r)
			return
		}
		format, overrides := subResponse(r.URL.Query().Get("format"), r.Header.Get("User-Agent"), rule, set)
		// Machine payload, format chosen by the client (User-Agent or ?format=).
		// Device binding is checked here and not on the page: the page is a browser
		// looking at an account, while this is an install asking for credentials — the
		// thing the cap is about. A refusal ends the request.
		if !rt.admitDevice(w, r, *u, set) {
			return
		}
		// Which app fetched it, for the user card and the statistics: buffered, written
		// with the access flush.
		rt.mgr.RecordSubClient(u.ID, r.Header.Get("User-Agent"),
			model.CleanHWID(r.Header.Get(model.HeaderHWID)),
			model.CleanDeviceField(r.Header.Get(model.HeaderDeviceOS)),
			model.CleanDeviceField(r.Header.Get(model.HeaderDeviceModel)),
			clientIP(r), time.Now())
		// allServers spans the local server plus each enabled, connected node, so the
		// payload carries one entry per protocol × server (single-server = local only).
		allServers, err := rt.subServers(set, u.ID, clientIP(r))
		if err != nil {
			rt.subUnavailable(w, u.ID, err)
			return
		}
		allServers = overrides.Apply(allServers)
		// A client that names its install gets an AmneziaWG key of its own, so two
		// devices on the account do not take the tunnel from each other.
		if hwid := model.CleanHWID(r.Header.Get(model.HeaderHWID)); hwid != "" &&
			sub.CarriesAWG(allServers, format, r.Header.Get("User-Agent")) {
			u.AWGPick = rt.mgr.AWGKeyForHWID(subActorCtx(r, *u), u.ID, hwid, awgDeviceName(r))
		}
		supportURL := rt.telegramSupportURL(r.Context(), set, *u)
		setSubHeaders(w, *u, set, supportURL)
		rt.setRoutingHeaders(w, r, set)
		switch format {
		case "clash":
			// Mihomo/Clash ignores the routing header — inject the routing rules
			// straight into the YAML by merging proxies into the template.
			ua := r.Header.Get("User-Agent")
			body := sub.ClashYAMLRule(*u, allServers, ua, overrides)
			// The operator's own stored template wins over the fetched one: they wrote
			// it, and a remote URL that has quietly changed under them is exactly what
			// storing it is meant to avoid.
			if tpl := strings.TrimSpace(set.SubTplClash); tpl != "" {
				body = sub.ClashWithTemplateRule(*u, allServers, tpl, ua, overrides)
			} else if set.SubRouting && strings.TrimSpace(set.SubRoutingMihomo) != "" {
				if tpl, err := rt.mgr.FetchRoutingTemplate(set.SubRoutingMihomo); err == nil {
					body = sub.ClashWithTemplateRule(*u, allServers, tpl, ua, overrides)
				}
			}
			w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
			// ?dl= makes the browser save the YAML as a file (the page's download
			// button) instead of showing it inline; real Clash clients omit it.
			if r.URL.Query().Get("dl") != "" {
				w.Header().Set("Content-Disposition", `attachment; filename="clash.yaml"`)
			}
			_, _ = w.Write([]byte(rt.pluginConfig(r.Context(), *u, plugin.SubClash, body)))
		case "singbox", "sing-box":
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			// A template that fails here has already passed validation on save, so a
			// failure now is worth a log line — but never worth a broken profile: the
			// renderer hands back the generated one and the user keeps working.
			body, err := sub.SingBoxWithTemplate(*u, allServers, set.SubTplSingBox,
				overrides.SingBox(sub.SingBoxCapsFor(r.Header.Get("User-Agent"))))
			if err != nil {
				slog.Warn("subscription: sing-box template failed, serving the generated profile", "err", err)
			}
			_, _ = w.Write([]byte(rt.pluginConfig(r.Context(), *u, plugin.SubSingBox, body)))
		case model.SubActionXrayJSON, "xray", "json":
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			body, err := sub.XrayJSONRule(*u, allServers, set.SubDPI, set.SubTplXray, r.Header.Get("User-Agent"), overrides)
			if err != nil {
				slog.Warn("subscription: xray template failed, serving the generated profile", "err", err)
			}
			_, _ = w.Write([]byte(rt.pluginConfig(r.Context(), *u, plugin.SubXray, body)))
		default:
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			links := rt.pluginLinks(r.Context(), *u, sub.ShareLinksRule(*u, allServers, r.Header.Get("User-Agent"), overrides))
			var body string
			if set.SubBase64 {
				body = sub.Base64Payload(links)
			} else {
				body = strings.Join(links, "\n")
				if supportURL != "" {
					body = "#support-url: " + supportURL + "\n" + body
				}
			}
			_, _ = w.Write([]byte(body))
		}

	case "logo.svg":
		// Honour a custom branding logo on the public subscription page too; falls
		// back to the built-in mark when none is set.
		b, err := branding.ReadLogo(rt.dataDir)
		if err != nil {
			b = sub.Logo()
		}
		w.Header().Set("Content-Type", branding.LogoContentType(b))
		w.Header().Set("Cache-Control", "public, max-age=300")
		_, _ = w.Write(b)

	case "manifest.webmanifest":
		// What "add to home screen" installs: this user's page, in a window of its own.
		logo, err := branding.ReadLogo(rt.dataDir)
		if err != nil {
			logo = sub.Logo()
		}
		w.Header().Set("Content-Type", "application/manifest+json")
		w.Header().Set("Cache-Control", "private, max-age=3600")
		w.Header().Set("Vary", "Accept-Language")
		_, _ = w.Write(sub.Manifest(set, u.SubToken, i18n.FromAcceptLanguage(r.Header.Get("Accept-Language")), branding.LogoContentType(logo)))

	case "tg.js":
		// The Telegram Mini App SDK, proxied through us: the panel fetches it from
		// telegram.org server-side and serves the cached copy from our own origin, so
		// the page never loads it straight from telegram.org (blocked in Russia — a
		// direct <script> there hangs the page until the connection times out).
		//
		// A COLD cache fetches inline (bounded by the manager's budget) so the first
		// visitor still gets the real SDK; if telegram.org is unreachable this serves
		// an EMPTY body instead. The page degrades cleanly on empty: window.Telegram
		// stays undefined, so it treats itself as a plain browser (INTG=false) exactly
		// as it did when telegram.org was loaded directly and blocked.
		//
		// private, not public: the body is the same non-secret SDK for everyone, but
		// the URL embeds the user's sub token — no reason to invite shared proxies to
		// key a cache entry (and a log line) on it. no-store on the empty reply so a
		// client doesn't pin the miss.
		js, ok := rt.mgr.TelegramWebAppSDK()
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		if ok {
			w.Header().Set("Cache-Control", "private, max-age=3600")
		} else {
			w.Header().Set("Cache-Control", "no-store")
		}
		_, _ = w.Write(js)

	case "qr.png":
		png, err := qrcode.Encode(sub.URL(set, u.SubToken), qrcode.Medium, 512)
		if err != nil {
			rt.currentDecoy().ServeHTTP(w, r) // keep the masquerade intact on internal errors
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(png)

	case "pay":
		if !subActionAllowed(r) {
			rt.currentDecoy().ServeHTTP(w, r)
			return
		}
		rt.handleSubPay(w, r, *u, set)

	case "cancel":
		if !subActionAllowed(r) {
			rt.currentDecoy().ServeHTTP(w, r)
			return
		}
		rt.handleSubCancel(w, r, *u, set)

	case "order":
		rt.handleSubOrder(w, r, *u)

	case "topup", "promo", "autorenew":
		if !subActionAllowed(r) {
			rt.currentDecoy().ServeHTTP(w, r)
			return
		}
		rt.handleSubWallet(w, r, leaf, *u, set)

	case "rotate":
		if !subActionAllowed(r) {
			rt.currentDecoy().ServeHTTP(w, r)
			return
		}
		rt.handleSubRotate(w, r, *u, set)

	case "churn":
		if !subActionAllowed(r) {
			rt.currentDecoy().ServeHTTP(w, r)
			return
		}
		rt.handleSubChurn(w, r, *u)

	case "devices/unbind":
		if !subActionAllowed(r) {
			rt.currentDecoy().ServeHTTP(w, r)
			return
		}
		rt.handleSubDeviceUnbind(w, r, *u, set)

	case "awg-keys/add", "awg-keys/delete":
		if !subActionAllowed(r) {
			rt.currentDecoy().ServeHTTP(w, r)
			return
		}
		rt.handleSubAWGKey(w, r, *u, set, leaf)

	default:
		// /app/<n> — deep-link hand-off page (opened in the external browser from the
		// Telegram Mini App so the client scheme actually launches).
		if rest, ok := strings.CutPrefix(leaf, "awg/"); ok {
			rt.serveAWG(w, r, u, set, rest)
			return
		}
		if rest, ok := strings.CutPrefix(leaf, "tg/"); ok {
			rt.serveTelegramQR(w, r, u, set, rest)
			return
		}
		if rest, ok := strings.CutPrefix(leaf, "wg/"); ok {
			rt.serveTurnWG(w, r, u, set, rest)
			return
		}
		if idx, ok := strings.CutPrefix(leaf, "app/"); ok {
			rt.handleSubApp(w, r, *u, set, idx)
			return
		}
		// /font/<file>.woff2 — self-hosted Mulish. Served from our own origin instead
		// of Google Fonts, which is throttled in Russia and would delay paint (the
		// stylesheet is render-blocking). Content is build-immutable and named per
		// subset+weight, so it caches for a year; private because the URL carries the
		// user's sub token, same as the other per-token assets.
		if name, ok := strings.CutPrefix(leaf, "font/"); ok {
			b, ok := sub.Font(name)
			if !ok {
				rt.currentDecoy().ServeHTTP(w, r) // unknown font ⇒ behave like any other 404
				return
			}
			w.Header().Set("Content-Type", "font/woff2")
			w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
			_, _ = w.Write(b)
			return
		}
		if name, ok := strings.CutPrefix(leaf, "theme/"); ok {
			rt.serveThemeFile(w, r, name)
			return
		}
		// The operator's picture for manual payment, under the user's own token like
		// the page that shows it. The URL carries the content hash, so a replaced
		// picture is a different address and this one can be cached for long.
		if leaf == "payimg" && set.BillingManualEnabled {
			b, err := rt.mgr.ManualPayImage()
			if err != nil || len(b) == 0 {
				rt.currentDecoy().ServeHTTP(w, r)
				return
			}
			h := w.Header()
			h.Set("Content-Type", payments.ManualPayImageContentType(b))
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("Cache-Control", "private, max-age=86400")
			_, _ = w.Write(b)
			return
		}
		rt.currentDecoy().ServeHTTP(w, r)
	}
}

// pluginNote is a plugin's reason for its price, or the plain words for one.
func pluginNote(q core.PlanQuote, lang i18n.Lang) string {
	if q.PluginNote != "" {
		return q.PluginNote
	}
	return i18n.T(lang, "sub.yourPrice")
}

// subPageCSP limits where the subscription page loads images and fonts from: this
// origin, the subscription address's (the page links its logo, QR and fonts there,
// and it can be another name than the one the page was opened by), and data: URIs.
func subPageCSP(subURL string) string {
	src := "'self' data: blob:"
	if u, err := url.Parse(subURL); err == nil && u.Scheme != "" && u.Host != "" {
		src = "'self' " + u.Scheme + "://" + u.Host + " data: blob:"
	}
	return "img-src " + src + "; font-src " + src + "; media-src " + src
}

// serveThemeFile serves a file of the page's theme plugin. Inert whatever it is: an
// SVG opened on its own runs no script (sandbox), and nothing is sniffed into
// something else. The URL changes with the package (?v=), so it caches for a day.
func (rt *Router) serveThemeFile(w http.ResponseWriter, r *http.Request, name string) {
	if rt.plugins == nil {
		rt.currentDecoy().ServeHTTP(w, r)
		return
	}
	b, ct, ok := rt.plugins.ThemeFile(name)
	if !ok {
		rt.currentDecoy().ServeHTTP(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", ct)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; img-src data:; style-src 'unsafe-inline'; sandbox")
	h.Set("Cache-Control", "private, max-age=86400")
	_, _ = w.Write(b)
}

// handleSubApp serves the redirect page for one client deep link, chosen by its
// index in the DeepLinks list (kept in sync with the subscription page's modal).
func (rt *Router) handleSubApp(w http.ResponseWriter, r *http.Request, u model.User, set *model.Settings, idxStr string) {
	n, err := strconv.Atoi(idxStr)
	if err != nil {
		rt.currentDecoy().ServeHTTP(w, r)
		return
	}
	lang := i18n.FromAcceptLanguage(r.Header.Get("Accept-Language"))
	links := sub.DeepLinks(sub.URL(set, u.SubToken), lang, set)
	if n < 0 || n >= len(links) {
		rt.currentDecoy().ServeHTTP(w, r)
		return
	}
	html, err := sub.AppRedirect(links[n].Href, lang)
	if err != nil {
		rt.currentDecoy().ServeHTTP(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(html)
}

// subActionAllowed is the guard on the subscription page's own actions — cancel a
// plan, start a payment, release a device. The token in the URL authenticates the
// account but says nothing about who is asking: a link that leaked into a chat, a
// referrer log or a browser's history is enough for another site to fire the
// request from the user's browser and cancel their plan or unbind their device.
//
// So the request must prove it came from the page. Two ways, either is enough:
// the page sends a custom header, which a cross-origin form or image cannot set
// without a preflight the panel never answers; and a modern browser labels the
// request's origin itself (Sec-Fetch-Site), where anything but "same-origin" is
// somebody else's page. A request with neither is refused — that is the shape of
// a curl by hand, which has no reason to reach this endpoint rather than the API.
//
// A refusal is served as the decoy, like every other unhappy path here: the
// masquerade must not change because somebody guessed a path.
func subActionAllowed(r *http.Request) bool {
	if r.Header.Get("X-RosPanel-Sub") != "" {
		return true
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin", "none":
		return true
	}
	return false
}

// handleSubCancel cancels the user's active paid plan from the subscription page
// (moves them to the free plan immediately). Only acts on an active paid plan, so
// a stray POST on a free/expired account is a no-op success.
func (rt *Router) handleSubCancel(w http.ResponseWriter, r *http.Request, u model.User, set *model.Settings) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	lang := i18n.FromAcceptLanguage(r.Header.Get("Accept-Language"))
	if !set.BillingEnabled {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": i18n.T(lang, "sub.unavailable")})
		return
	}
	if rt.mgr.ActivePaidPlan(u) == nil {
		writeOK(w) // nothing active to cancel
		return
	}
	if err := rt.mgr.CancelUserPlan(subActorCtx(r, u), u.ID); err != nil {
		writeSubErr(w, err, lang)
		return
	}
	writeOK(w)
}

// handleSubPay starts a plan payment from the subscription page and returns the
// hosted pay URL as JSON, so the page can redirect the user to the provider. The
// token already authenticated the user; the plan is applied later by the provider
// webhook/poll (no Telegram needed). Errors return a plain JSON message instead of
// the decoy — the caller is a verified token holder acting on their own account.
func (rt *Router) handleSubPay(w http.ResponseWriter, r *http.Request, u model.User, set *model.Settings) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	lang := i18n.FromAcceptLanguage(r.Header.Get("Accept-Language"))
	if !set.BillingEnabled {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": i18n.T(lang, "sub.payUnavailable")})
		return
	}
	var req struct {
		PlanID   int64  `json:"plan_id"`
		Provider string `json:"provider"`
		// Balance pays the whole price from the balance, which the page offers only
		// when the balance covers it. ExpireAt is the expiry the page was rendered with:
		// a second click after the first one went through is refused.
		Balance  bool  `json:"balance"`
		ExpireAt int64 `json:"expire_at"`
		// Periods: how many of the plan's periods to buy (0 = one).
		Periods int `json:"periods"`
		// Kind: "" or plan, change, devices, traffic. Devices: the extra devices a plan
		// comes with (absent = the ones held), or how many to add. Pack: the traffic pack.
		Kind    string `json:"kind"`
		Devices *int   `json:"devices"`
		Pack    int    `json:"pack"`
		// ReturnURL is where the payer lands after a hosted-form payment: the page
		// sends its own address, or the Mini App entrance when paying from Telegram.
		ReturnURL string `json:"return_url"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Periods = max(req.Periods, 1)
	p := core.Purchase{Kind: req.Kind, PlanID: req.PlanID, Periods: req.Periods, Devices: core.KeepDevices, Pack: req.Pack}
	switch req.Kind {
	case "", model.OrderPlan:
		p.Kind = model.OrderPlan
		if req.Devices != nil {
			p.Devices = max(*req.Devices, 0)
		}
	case model.OrderChange:
	case model.OrderDevices:
		if req.Devices == nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": i18n.T(lang, "sub.payFailed")})
			return
		}
		p.Devices = *req.Devices
	case model.OrderTraffic:
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": i18n.T(lang, "sub.payFailed")})
		return
	}
	// A negative expiry would be the API's "no check" — never the page's to send.
	if req.ExpireAt < 0 {
		req.ExpireAt = -2
	}
	// What the balance covers is bought from it, whichever button asked: the page
	// cannot know the price of every combination of term and devices.
	if !req.Balance {
		if q, err := rt.mgr.QuotePurchase(u, p); err == nil && q.MoneyRub == 0 {
			req.Balance = true
		}
	}
	if req.Balance {
		if _, err := rt.mgr.BuyFromBalance(subActorCtx(r, u), u.ID, p, req.ExpireAt); err != nil {
			writeSubErr(w, err, lang)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"done": true})
		return
	}
	// Manual payment — asked for by name, or the only method the operator offers ⇒
	// create a pending order and return the instructions for the page to show (an
	// admin confirms the transfer later).
	if req.Provider == sub.ManualPayKey ||
		(req.Provider == "" && rt.mgr.ManualPayment() && len(rt.mgr.PaymentMethods()) == 0) {
		_, msg, err := rt.mgr.RequestPurchaseManual(subActorCtx(r, u), lang, u.ID, p)
		if err != nil {
			writeSubErr(w, err, lang)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"manual": true, "message": msg,
			"image": rt.manualPayImageURL(u, set)})
		return
	}
	returnURL := sanitizeReturnURL(req.ReturnURL)
	if returnURL == "" {
		returnURL = sub.URL(set, u.SubToken)
	}
	order, err := rt.mgr.StartPurchase(subActorCtx(r, u), lang, u.ID, p, req.Provider, returnURL)
	if err != nil {
		writeSubErr(w, err, lang)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"pay_url": order.PayURL})
}

// sanitizeReturnURL keeps only http(s) URLs with a host, so a crafted page payload
// cannot turn the payer's success button into a javascript: or data: link.
func sanitizeReturnURL(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	return s
}

// subPaymentWatchWindow caps how long the page shows "payment processing" for a
// pending order. The server keeps polling and will still apply a late payment; the
// banner just stops after this so it can't hang for hours on an abandoned checkout.
const subPaymentWatchWindow = 30 * time.Minute

// handleSubOrder reports whether the user has an automatic payment still being
// processed (and recent), so the page can show a "payment in progress" state and
// poll until the provider webhook/poll confirms it.
func (rt *Router) handleSubOrder(w http.ResponseWriter, r *http.Request, u model.User) {
	order, err := rt.mgr.Store().LatestPendingProviderOrder(u.ID)
	if err != nil || order == nil ||
		(order.CreatedAt > 0 && time.Now().Unix()-order.CreatedAt > int64(subPaymentWatchWindow.Seconds())) {
		// Nothing waiting: say what the newest payment did, so a page that was
		// watching it can tell its user — someone paying here may have no bot to be
		// told in.
		resp := map[string]any{"pending": false}
		since := time.Now().Add(-subPaymentWatchWindow).Unix()
		if paid, err := rt.mgr.Store().LatestPaidOrder(u.ID, since); err == nil {
			lang := i18n.FromAcceptLanguage(r.Header.Get("Accept-Language"))
			msg := i18n.T(lang, "sub.paidTopup", paid.AmountRub)
			if paid.Kind == model.OrderPlan {
				msg = i18n.T(lang, "sub.paidPlan", paid.PlanName)
			} else if paid.Kind != model.OrderTopup {
				msg = i18n.T(lang, "notify.userPaidAddon", core.OrderSubject(lang, paid))
			}
			resp["done"] = map[string]any{"order_id": paid.ID, "message": msg}
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"pending":   true,
		"order_id":  order.ID,
		"plan_name": order.PlanName,
		"amount":    order.AmountRub,
	})
}

// manualPayImageURL is the operator's picture for manual payment, addressed on the
// user's own subscription page — "" when none is uploaded. The version comes from the
// content hash, so the address changes with the picture and the browser may cache it.
func (rt *Router) manualPayImageURL(u model.User, set *model.Settings) string {
	v, err := rt.mgr.ManualPayImageVersion()
	if err != nil || v == "" {
		return ""
	}
	return sub.URL(set, u.SubToken) + "/payimg?v=" + v
}

// buildBilling assembles the optional "renew / pay" block for the subscription
// page: the active plan, its paid expiry, and the paid tariffs the user can buy or
// extend. Returns a zero (hidden) block unless billing is on with at least one
// enabled paid plan.
func (rt *Router) buildBilling(u model.User, set *model.Settings, lang i18n.Lang, methods []string) sub.Billing {
	if !set.BillingEnabled {
		return sub.Billing{}
	}
	// No plan attached at all (an admin-provisioned user, not a billing customer):
	// show neither tariffs nor a pay button. Billing may still be on for the users
	// who registered through the bot and did get a plan.
	if u.PlanID == 0 {
		return sub.Billing{}
	}
	plans, err := rt.mgr.ListTariffPlans(false)
	if err != nil {
		return sub.Billing{}
	}
	subURL := sub.URL(set, u.SubToken)
	b := sub.Billing{
		Show:        true,
		ExpireAt:    u.ExpireAt,
		CurrentPlan: rt.mgr.PlanName(u.PlanID),
		PayPath:     subURL + "/pay",
		CancelPath:  subURL + "/cancel",
		OrderPath:   subURL + "/order",
		Note:        strings.TrimSpace(set.BillingPaymentNote),
	}
	if u.ExpireAt > 0 {
		b.ExpireText = i18n.T(lang, "sub.until", time.Unix(u.ExpireAt, 0).Format("02.01.2006"))
	}
	// While a paid plan is active, switching is blocked: offer only that plan
	// (renewal) plus cancellation. Otherwise offer every paid plan to buy.
	if active := rt.mgr.ActivePaidPlan(u); active != nil {
		b.Locked = true
		b.Cancelable = true
		// A lifetime plan has nothing to renew; a renewal the window or the prepaid
		// cap holds back says when it opens instead.
		if at := rt.mgr.RenewOpensAt(set, u, active, time.Now().Unix()); at > 0 {
			b.RenewOpens = i18n.T(lang, "sub.renewOpens", core.RenewOpensText(at, rt.mgr.Location()))
		} else if active.PeriodDays > 0 {
			b.Plans = []sub.BillingPlan{{
				ID: active.ID, Name: active.Name, Label: payPlanLabel(lang, *active), Current: true,
			}}
		}
	} else {
		for _, p := range plans {
			if p.IsFree() {
				continue // paid plans only (no free/trial self-select)
			}
			b.Plans = append(b.Plans, sub.BillingPlan{
				ID: p.ID, Name: p.Name, Label: payPlanLabel(lang, p), Current: p.ID == u.PlanID,
			})
		}
	}
	// What each plan costs this user now: a discount code shows in the price, and a
	// balance that covers it turns the button into "pay from balance".
	for i := range b.Plans {
		plan, err := rt.mgr.Store().GetTariffPlan(b.Plans[i].ID)
		if err != nil {
			continue
		}
		q := rt.mgr.QuotePlan(u, plan)
		if q.DiscountRub > 0 || q.PluginDiscountRub > 0 || q.Devices > 0 {
			shown := *plan
			shown.PriceRub = q.TotalRub
			b.Plans[i].Label = payPlanLabel(lang, shown)
		}
		if q.DiscountRub > 0 || q.PluginDiscountRub > 0 {
			b.Plans[i].OldPrice = i18n.T(lang, "sub.price", q.PriceRub)
		}
		switch {
		case q.DiscountRub > 0:
			b.Plans[i].Promo = i18n.T(lang, "sub.planPromo", q.PromoCode, q.DiscountRub)
		case q.PluginDiscountRub > 0: // a plugin's price for this user, with its reason
			b.Plans[i].Promo = i18n.T(lang, "sub.planPluginPrice", pluginNote(q, lang), q.PluginDiscountRub)
		}
		b.Plans[i].FromBalance = q.MoneyRub == 0
		b.Plans[i].Free = q.TotalRub == 0
		b.Plans[i].Button = payButton(lang, q, b.Locked)
		// A new plan that sells extra devices: how many to take (a renewal keeps them).
		if cur := rt.mgr.ActivePaidPlan(u); plan.SellsDevices() && (cur == nil || cur.ID != plan.ID) {
			for n := 0; n <= min(plan.DeviceMax, 8); n++ {
				label := i18n.TN(lang, "sub.devicesOpt", plan.DeviceLimit+n)
				if n > 0 {
					label += " " + i18n.T(lang, "sub.devicesOptPrice", n*plan.DevicePrice)
				}
				b.Plans[i].Devices = append(b.Plans[i].Devices, sub.DeviceOption{Extra: n, Label: label})
			}
		}
		// Several periods at once, when the operator sells them: one option each.
		if offers := rt.mgr.PeriodOffers(u, plan); len(offers) > 1 {
			for _, o := range offers {
				b.Plans[i].Options = append(b.Plans[i].Options, sub.PlanOption{
					Periods: o.Periods, Label: core.PeriodLabel(lang, plan, o),
					FromBalance: o.MoneyRub == 0, Button: payButton(lang, o, b.Locked),
				})
			}
		}
	}
	loc := rt.mgr.Location()
	for _, o := range rt.mgr.ChangeOffers(u) {
		until := time.Unix(o.Quote.ExpireAt, 0).In(loc).Format("02.01.2006")
		label := i18n.T(lang, "sub.changeDown", o.Plan.Name, until)
		badge := i18n.T(lang, "sub.changeDownBadge", until)
		if o.Quote.Upgrade {
			label = i18n.T(lang, "sub.changeUp", o.Plan.Name, o.Quote.TotalRub)
			badge = i18n.T(lang, "sub.changeUpBadge", o.Quote.TotalRub)
		}
		b.Changes = append(b.Changes, sub.Extra{Kind: model.OrderChange, PlanID: o.Plan.ID, Label: label,
			FromBalance: o.Quote.MoneyRub == 0, Name: o.Plan.Name, Sub: payPlanLabel(lang, o.Plan),
			Badge: badge, Up: o.Quote.Upgrade})
	}
	if a := rt.mgr.Addons(u); a.Any() {
		b.Stamp = a.Stamp
		// Devices as one offer with a count to pick, not a card per count.
		if a.DevicesMax > 0 {
			// The price is for the rest of the term, so the term is named: the date it
			// runs to and the days that leaves.
			left := max((u.ExpireAt-time.Now().Unix()+86399)/86400, 1)
			until := time.Unix(u.ExpireAt, 0).In(loc).Format("02.01")
			e := sub.Extra{Kind: model.OrderDevices, PlanID: u.PlanID, N: 1,
				Name: i18n.T(lang, "sub.addDevicesTitle"),
				Sub:  i18n.T(lang, "sub.addDevicesEach", a.DevicePrice, until, i18n.TN(lang, "notify.days", int(left)))}
			for n := 1; n <= min(a.DevicesMax, 10); n++ {
				q, err := rt.mgr.QuotePurchase(u, core.Purchase{Kind: model.OrderDevices, Devices: n})
				if err != nil {
					continue
				}
				e.Counts = append(e.Counts, sub.ExtraCount{N: n, Label: i18n.TN(lang, "sub.addDevicesName", n),
					Button: i18n.T(lang, "sub.buyFor", q.PriceRub), FromBalance: q.MoneyRub == 0})
			}
			if len(e.Counts) > 0 {
				e.Badge, e.FromBalance = e.Counts[0].Button, e.Counts[0].FromBalance
				b.Addons = append(b.Addons, e)
			}
		}
		for i, p := range a.Packs {
			q, err := rt.mgr.QuotePurchase(u, core.Purchase{Kind: model.OrderTraffic, Pack: i})
			if err != nil {
				continue
			}
			b.Addons = append(b.Addons, sub.Extra{Kind: model.OrderTraffic, PlanID: u.PlanID, N: i,
				Label: i18n.T(lang, "sub.packLabel", p.GB, p.PriceRub), FromBalance: q.MoneyRub == 0,
				Name: i18n.T(lang, "sub.packName", p.GB), Sub: i18n.T(lang, "sub.packSub"),
				Badge: i18n.T(lang, "sub.price", q.PriceRub)})
		}
	}
	rt.buildWallet(&b, u, set, lang, subURL)
	b.History = rt.buildHistory(u, lang)
	// Manual first: it is the method that needs no setup, so where both are offered it
	// is the one a user falls back to.
	b.Manual = rt.mgr.ManualPayment()
	if b.Manual {
		b.Providers = append(b.Providers, sub.BillingPay{
			Key: sub.ManualPayKey, Label: rt.mgr.ManualPaymentLabel(lang),
		})
	}
	for _, m := range methods {
		b.Providers = append(b.Providers, sub.BillingPay{Key: m, Label: rt.mgr.ProviderLabel(m)})
	}
	b.ManualOnly = b.Manual && len(b.Providers) == 1
	// Nothing to pay with: offer no plans rather than a button that can only fail —
	// except those the balance pays for, and of their terms only the ones it covers.
	// An active plan can still be cancelled.
	if len(b.Providers) == 0 {
		onlyBalance := func(list []sub.Extra) []sub.Extra {
			var out []sub.Extra
			for _, e := range list {
				if e.FromBalance {
					out = append(out, e)
				}
			}
			return out
		}
		b.Changes, b.Addons = onlyBalance(b.Changes), onlyBalance(b.Addons)
		kept := b.Plans[:0]
		for _, p := range b.Plans {
			if !p.FromBalance {
				continue
			}
			opts := []sub.PlanOption{}
			for _, o := range p.Options {
				if o.FromBalance {
					opts = append(opts, o)
				}
			}
			p.Options = opts
			if len(opts) <= 1 {
				p.Options = nil
			}
			kept = append(kept, p)
		}
		b.Plans = kept
		b.Topup = false
	}
	// Hide only when there's truly nothing to do: no plans to buy/renew, no active
	// plan to cancel, and no wallet to look at.
	if len(b.Plans) == 0 && !b.Cancelable && !b.Wallet && !b.Promo && b.RefLink == "" {
		return sub.Billing{}
	}
	return b
}

// payPlanLabel renders a paid plan's price/period, e.g. "199 ₽ / 30 d".
func payPlanLabel(lang i18n.Lang, p model.TariffPlan) string {
	if p.PeriodDays > 0 {
		return i18n.T(lang, "sub.pricePeriod", p.PriceRub, i18n.TN(lang, "sub.periodDays", p.PeriodDays))
	}
	return i18n.T(lang, "sub.price", p.PriceRub)
}

// isBrowser reports whether the request looks like a web browser (so we serve
// the human page instead of the machine subscription payload).
//
// Accept: text/html alone is not proof: some proxy apps fetch the subscription with
// a browser-like Accept — Happ 6.x on iOS does — and answering them with the page
// leaves the app with "there are no server links". A User-Agent that names a known
// client therefore wins over the Accept header.
func isBrowser(r *http.Request) bool {
	if !strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/html") {
		return false
	}
	return !isProxyClientUA(r.Header.Get("User-Agent"))
}

// proxyClientUAs are User-Agent fragments of subscription clients that are not
// browsers, on top of model.IsXrayCoreClient and the sing-box apps subFormatFor
// knows. Lower-case; matched as substrings. The short or generic names carry their
// "/" so a browser's User-Agent cannot match them by accident. subFormatFor's bare
// "meta" is not reused here: a browser or in-app webview may carry the word.
var proxyClientUAs = []string{
	"clash", "mihomo", "stash/",
	"v2raytun", "hiddify", "karing", "nekobox", "nekoray", "throne/", "shadowrocket",
	"quantumult", "loon/", "surge/", "foxray", "v2box", "incy", "lxbox-android/", "ghostlane/",
}

// isProxyClientUA reports whether a User-Agent belongs to a known subscription client.
func isProxyClientUA(userAgent string) bool {
	ua := strings.ToLower(userAgent)
	if ua == "" {
		return false
	}
	if model.IsXrayCoreClient(ua) || subFormatFor(ua) == "singbox" {
		return true
	}
	for _, k := range proxyClientUAs {
		if strings.Contains(ua, k) {
			return true
		}
	}
	return false
}

// hasTurnInbound reports whether the user may use a WireGuard inbound on any of these
// servers.
func hasTurnInbound(servers []sub.Server) bool {
	for _, s := range servers {
		for _, in := range s.Custom {
			if in.Protocol == model.InbTurnVK && !s.Hidden[model.SubProtoCustom] && s.Access.AllowsInbound(in.ID) {
				return true
			}
		}
	}
	return false
}

// servePage renders the human-facing subscription page. It returns an error
// (writing nothing) instead of a 500 so the caller can fall through to the decoy
// and keep the masquerade intact.
// lang comes from the caller's Accept-Language: the subscription page is the one
// surface a VPN *user* sees, and the panel knows nothing about their language
// preference, so the browser decides it per request.
func (rt *Router) servePage(w http.ResponseWriter, u model.User, set *model.Settings, access sub.Access, lang i18n.Lang, clientIP string, awgPick int64) error {
	// Span the local server + each enabled node so the page's individual-config list
	// covers every server (single-server ⇒ just the local set).
	// A required HWID means the browser cannot fetch the machine payload — so the
	// page must not offer a download button that answers 403 to its own owner.
	showDownload := !(set.HWIDEnabled && set.HWIDRequire)
	servers, err := rt.subServers(set, u.ID, clientIP)
	if err != nil {
		return fmt.Errorf("%w: %w", errSubUnavailable, err)
	}
	// The VK Turn Proxy link carries the user's tunnel key, which a user who has never
	// downloaded a tunnel config does not have yet.
	if hasTurnInbound(servers) {
		if err := rt.mgr.ClaimTunnelIdentity(&u); err != nil {
			slog.Warn("sub: tunnel identity", "user", u.ID, "err", err)
		}
	}
	rt.subNotices(&access, set, servers, lang)
	devices := rt.buildDevices(u, set, lang)
	devices.AWG = rt.buildAWGKeys(u, set, awgPick)
	// The TURN cards' import links carry the key itself: written with the picked one.
	if devices.AWG.Pick != 0 {
		if key, err := rt.mgr.AWGKeyByID(u.ID, devices.AWG.Pick); err == nil && key != nil {
			u.AWGPick = key
		}
	}
	html, err := sub.Page(u, set, servers, rt.buildBilling(u, set, lang, rt.mgr.PaymentMethods()),
		devices, access, showDownload, lang)
	if err != nil {
		return err
	}
	// Images and fonts only from the panel: a plugin's theme stylesheet or a Markdown
	// block cannot pull anything from elsewhere — a host blocked in the reader's
	// country hangs the page, and any other one learns who opened it.
	w.Header().Set("Content-Security-Policy", subPageCSP(sub.URL(set, u.SubToken)))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(html)
	return nil
}

// telegramSupportURL is the Happ/INCY support-url (Telegram user bot deep link),
// or "" when the user bot is disabled or its @username can't be resolved.
func (rt *Router) telegramSupportURL(ctx context.Context, set *model.Settings, u model.User) string {
	if !set.TGUserBotEnabled {
		return ""
	}
	bot := botUsername(ctx, set.TGUserBotToken, set.TelegramProxyURL())
	if bot == "" {
		return ""
	}
	// Already linked, or binding switched off: just point at the bot.
	if u.TgChatID != 0 || !set.SubTGBind {
		return telegram.UserBotLink(bot)
	}
	// Reuse the bind code while it is still valid instead of minting one per fetch.
	// This runs on the public subscription path, so a fresh code meant an UPDATE on
	// users for every request a client made — and it invalidated the code handed out
	// moments earlier, so a support-url a user had just been shown stopped working.
	if u.UserTgLinkCodeFresh() {
		return telegram.UserDeepLink(bot, u.TgLinkCode)
	}
	code, err := rt.mgr.GenerateUserTgLinkCode(u.ID)
	if err != nil {
		return telegram.UserBotLink(bot)
	}
	return telegram.UserDeepLink(bot, code)
}

// buildDevices assembles the page's device block. Empty (Show false) unless device
// binding is on — with the feature off the rows are meaningless, and a user who
// never had a cap has no reason to be shown a device roster.
func (rt *Router) buildDevices(u model.User, set *model.Settings, lang i18n.Lang) sub.Devices {
	if !set.HWIDEnabled {
		return sub.Devices{}
	}
	list, err := rt.mgr.UserDevices(u.ID)
	if err != nil {
		// The page is worth more than this block: render without it rather than fail
		// the whole request over a roster we couldn't read.
		log.Printf("sub: device list for user %d: %v", u.ID, err)
		return sub.Devices{}
	}
	capacity := set.DeviceCap(u)
	d := sub.Devices{
		Show:       true,
		Count:      len(list),
		Limit:      capacity,
		UnbindPath: sub.URL(set, u.SubToken) + "/devices/unbind",
		CountText:  strconv.Itoa(len(list)),
	}
	if capacity > 0 {
		d.CountText = fmt.Sprintf("%d / %d", len(list), capacity)
	}
	now := time.Now().Unix()
	for _, dev := range list {
		d.List = append(d.List, sub.DeviceRow{
			HWID:     dev.HWID,
			Title:    subDeviceTitle(dev),
			Sub:      subDeviceSub(dev),
			LastSeen: sub.RelTime(now-dev.LastSeen, lang),
		})
	}
	return d
}

// subDeviceTitle names a device the way its owner would recognise it: the model the
// client reported, else the platform, else the raw id (which is all a minimal client
// sends).
func subDeviceTitle(d model.Device) string {
	switch {
	case d.Model != "":
		return d.Model
	case d.OS != "":
		return d.OS
	default:
		return d.HWID
	}
}

// subDeviceSub is the second line: platform and version, skipping whatever the
// client didn't send and never repeating the title.
func subDeviceSub(d model.Device) string {
	parts := make([]string, 0, 2)
	if d.OS != "" && d.OS != subDeviceTitle(d) {
		parts = append(parts, d.OS)
	}
	if d.OSVersion != "" {
		parts = append(parts, d.OSVersion)
	}
	return strings.Join(parts, " ")
}

// handleSubDeviceUnbind releases one of the caller's own devices. The sub token is
// the authentication: it names exactly one account, and the handler only ever
// touches that account's rows.
func (rt *Router) handleSubDeviceUnbind(w http.ResponseWriter, r *http.Request, u model.User, set *model.Settings) {
	if r.Method != http.MethodPost {
		rt.currentDecoy().ServeHTTP(w, r)
		return
	}
	if !set.HWIDEnabled {
		// Nothing to unbind while the feature is off, and answering anything else
		// would describe the panel's configuration to whoever holds the link.
		writeErrCode(w, http.StatusNotFound, "err.deviceNotFound", "устройство не найдено")
		return
	}
	var req struct {
		HWID string `json:"hwid"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	hwid := model.CleanHWID(req.HWID)
	if hwid == "" {
		writeErrCode(w, http.StatusBadRequest, "err.deviceHWIDEmpty", "не указано устройство")
		return
	}
	ok, err := rt.mgr.UnbindDevice(subActorCtx(r, u), u.ID, hwid)
	if err != nil {
		writeManagerErr(w, err)
		return
	}
	if !ok {
		writeErrCode(w, http.StatusNotFound, "err.deviceNotFound", "устройство не найдено")
		return
	}
	writeOK(w)
}

// buildAWGKeys assembles the tunnel key picker (AmneziaWG, WireGuard, TURN): the reader's device keys,
// which one the configs are written with (pick, 0 = the main key, an id the user does
// not hold is the main key too), and whether they may make another.
func (rt *Router) buildAWGKeys(u model.User, set *model.Settings, pick int64) sub.AWGKeys {
	list, capacity, err := rt.mgr.UserAWGKeys(u.ID)
	if err != nil {
		log.Printf("sub: awg keys for user %d: %v", u.ID, err)
		return sub.AWGKeys{}
	}
	base := sub.URL(set, u.SubToken)
	keys := map[int64]model.AWGKey{}
	for i, d := range list[:model.ActiveAWGDevices(len(list), capacity)] {
		keys[d.ID] = model.AWGKey{ID: d.ID, Key: list[i].PrivateKey, Slot: d.Slot}
	}
	k := sub.AWGKeys{
		Show: true, Count: len(list) + 1, Limit: capacity,
		CanAdd:  len(list)+1 < capacity,
		AddPath: base + "/awg-keys/add", DeletePath: base + "/awg-keys/delete",
	}
	// A key past a cap lowered since is listed, to be deleted, but cannot be picked:
	// it would not connect anywhere.
	active := model.ActiveAWGDevices(len(list), capacity)
	for i, d := range list {
		row := sub.AWGKeyRow{ID: d.ID, Name: d.Name, Off: i >= active, Selected: d.ID == pick && i < active}
		if row.Selected {
			k.Pick = d.ID
		}
		k.List = append(k.List, row)
	}
	return sub.WithKeys(k, keys)
}

// handleSubAWGKey makes or deletes one of the caller's own tunnel device keys. The
// sub token names the account, and only that account's keys are touched.
func (rt *Router) handleSubAWGKey(w http.ResponseWriter, r *http.Request, u model.User, set *model.Settings, leaf string) {
	if r.Method != http.MethodPost {
		rt.currentDecoy().ServeHTTP(w, r)
		return
	}
	// Only for a user some server gives AmneziaWG or WireGuard: anyone else has no use
	// for a key, and the reply must not tell a link holder how the fleet is set up.
	servers, err := rt.subServers(set, u.ID, clientIP(r))
	if err != nil {
		rt.subUnavailable(w, u.ID, err)
		return
	}
	if !sub.HasTunnel(servers) {
		rt.currentDecoy().ServeHTTP(w, r)
		return
	}
	var req struct {
		Name string `json:"name"`
		ID   int64  `json:"id"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := subActorCtx(r, u)
	// The reader is a subscriber, not an operator: a refusal is worded in their
	// language, and a fault is not described to them at all.
	fail := func(err error) {
		var ve *core.ValidationError
		if !errors.As(err, &ve) {
			log.Printf("sub: device key for user %d: %v", u.ID, err)
			writeErr(w, http.StatusInternalServerError, "")
			return
		}
		lang := i18n.FromAcceptLanguage(r.Header.Get("Accept-Language"))
		writeCoded(w, ve.Code, ve.Args, core.UserError(err, lang))
	}
	if leaf == "awg-keys/delete" {
		if err := rt.mgr.DeleteUserAWGKey(ctx, u.ID, req.ID); err != nil {
			fail(err)
			return
		}
		writeOK(w)
		return
	}
	d, _, err := rt.mgr.AddUserAWGKey(ctx, u.ID, req.Name, "")
	if err != nil {
		fail(err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"id": d.ID})
}

// handleSubChurn takes the reader's answer to why they did not renew.
func (rt *Router) handleSubChurn(w http.ResponseWriter, r *http.Request, u model.User) {
	if r.Method != http.MethodPost {
		rt.currentDecoy().ServeHTTP(w, r)
		return
	}
	var req struct {
		Reason  string `json:"reason"`
		Comment string `json:"comment"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := rt.mgr.AnswerChurn(subActorCtx(r, u), u.ID, req.Reason, req.Comment, "page"); err != nil {
		writeSubErr(w, err, i18n.FromAcceptLanguage(r.Header.Get("Accept-Language")))
		return
	}
	writeOK(w)
}

// handleSubRotate reissues the user's own subscription link, when the operator allows
// it, at most once per the interval they set: the old one stops working, and the
// answer carries the new page's address.
func (rt *Router) handleSubRotate(w http.ResponseWriter, r *http.Request, u model.User, set *model.Settings) {
	if r.Method != http.MethodPost || set.SubSelfRotateHours <= 0 {
		rt.currentDecoy().ServeHTTP(w, r)
		return
	}
	now := time.Now().Unix()
	ok, err := rt.mgr.Store().ClaimSelfRotate(u.ID, now, int64(set.SubSelfRotateHours)*3600)
	if err != nil {
		writeSubErr(w, err, i18n.FromAcceptLanguage(r.Header.Get("Accept-Language")))
		return
	}
	if !ok {
		writeErrCode(w, http.StatusTooManyRequests, "err.tooManyAttempts", "слишком много попыток, повторите позже")
		return
	}
	// The keys go with the link: configs already imported from a leaked link stop
	// working too, not just its refreshes.
	ctx := subActorCtx(r, u)
	if _, err := rt.mgr.ResetUserUUID(ctx, u.ID); err != nil {
		_ = rt.mgr.Store().ReleaseSelfRotate(u.ID, now)
		writeSubErr(w, err, i18n.FromAcceptLanguage(r.Header.Get("Accept-Language")))
		return
	}
	nu, err := rt.mgr.RotateSubToken(ctx, u.ID)
	if err != nil {
		writeSubErr(w, err, i18n.FromAcceptLanguage(r.Header.Get("Accept-Language")))
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": sub.URL(set, nu.SubToken)})
}

// admitDevice runs the HWID device cap for one subscription fetch. It returns true
// when the payload should be served; on a refusal it has already written the reply.
//
// The reply is a 403 with a human sentence rather than the decoy: the caller holds a
// valid token, so there is nothing left to hide from them, and a client that shows
// the body (or an operator reading a support screenshot) gets told which limit was
// hit instead of "update failed".
func (rt *Router) admitDevice(w http.ResponseWriter, r *http.Request, u model.User, set *model.Settings) bool {
	d := model.Device{
		HWID:      model.CleanHWID(r.Header.Get(model.HeaderHWID)),
		OS:        model.CleanDeviceField(r.Header.Get(model.HeaderDeviceOS)),
		OSVersion: model.CleanDeviceField(r.Header.Get(model.HeaderOSVersion)),
		Model:     model.CleanDeviceField(r.Header.Get(model.HeaderDeviceModel)),
		App:       model.CleanDeviceApp(r.Header.Get("User-Agent")),
		IP:        clientIP(r),
		LastSeen:  time.Now().Unix(),
	}
	v := rt.mgr.AdmitDevice(subActorCtx(r, u), u, set, d)
	if v.Allow {
		return true
	}
	lang := i18n.FromAcceptLanguage(r.Header.Get("Accept-Language"))
	msg := i18n.T(lang, "sub.deviceRequired")
	switch {
	case v.ByPlugin && v.Reason != "":
		msg = v.Reason
	case v.ByPlugin:
		msg = i18n.T(lang, "sub.deviceRefused")
	case d.HWID != "":
		msg = fmt.Sprintf(i18n.T(lang, "sub.deviceLimitReached"), v.Count, v.Cap)
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write([]byte(msg))
	return false
}

// setSubHeaders adds the standard subscription headers every client reads:
// title, update interval, usage/quota/expiry, profile web page, and Happ support-url.
func setSubHeaders(w http.ResponseWriter, u model.User, set *model.Settings, supportURL string) {
	title := sub.SubTitle(u, set)
	// Go canonicalizes header keys on the wire and clients match case-insensitively
	// (RFC 7230), so a single canonical "Profile-Title" suffices — a second
	// lowercase Set() would just overwrite this with the same value.
	w.Header().Set("Profile-Title", "base64:"+base64.StdEncoding.EncodeToString([]byte(title)))
	// 0 = never: omit the header so clients don't auto-refresh.
	if set.SubUpdateInterval > 0 {
		w.Header().Set("Profile-Update-Interval", strconv.Itoa(set.SubUpdateInterval))
	}
	// used = upload+download, total = limit; 0 means unlimited / never.
	w.Header().Set("Subscription-Userinfo", fmt.Sprintf(
		"upload=%d; download=%d; total=%d; expire=%d",
		u.UsedUp, u.UsedDown, u.DataLimit, u.ExpireAt))
	// The apps show it as a button that opens a browser: only while there is a page.
	if set.SubPageReachable() {
		w.Header().Set("Profile-Web-Page-Url", sub.URL(set, u.SubToken))
	}
	if supportURL != "" {
		// Happ shows it as a support button on the traffic bar; Telegram links get
		// the TG icon. Points the client at the public user bot.
		w.Header().Set("support-url", supportURL)
	}
	// The operator's announcement, rendered as a line inside the client itself (Happ,
	// v2RayTun). base64 is not optional: HTTP header values are ASCII, and the text is
	// Cyrillic — raw UTF-8 bytes survive Go but get mangled by a proxy in front. Every
	// panel that ships this header base64s it unconditionally, and clients expect the
	// "base64:" prefix.
	if moved := strings.TrimSpace(set.SubMovedTo); moved != "" {
		w.Header().Set("moved-permanently-to", strings.ReplaceAll(moved, model.SubPageToken, u.SubToken))
	}
	if a := strings.TrimSpace(set.SubAnnounce); a != "" {
		w.Header().Set("Announce", "base64:"+base64.StdEncoding.EncodeToString([]byte(a)))
	}
	w.Header().Set("Cache-Control", "no-store")
}

// setRoutingHeaders attaches the RoscomVPN-style auto-routing headers honored by
// Happ / INCY: "routing" carries the actual deeplink (happ:// / incy://) — the
// fetched content of the configured URL, NOT the URL itself — and
// "routing-enable" turns it on. The deeplink source is chosen by User-Agent.
func (rt *Router) setRoutingHeaders(w http.ResponseWriter, r *http.Request, set *model.Settings) {
	if !set.SubRouting {
		return
	}
	ua := strings.ToLower(r.Header.Get("User-Agent"))
	url := set.SubRoutingHapp // default to the Happ profile
	switch {
	case strings.Contains(ua, "incy"):
		url = set.SubRoutingIncy
	case strings.Contains(ua, "clash"), strings.Contains(ua, "mihomo"),
		strings.Contains(ua, "meta"), strings.Contains(ua, "stash"):
		// Clash/Mihomo gets its rules injected into the YAML, not via a header.
		return
	}
	if strings.TrimSpace(url) == "" {
		return
	}
	deeplink, err := rt.mgr.FetchRoutingTemplate(url)
	if err != nil {
		return
	}
	w.Header().Set("routing", strings.TrimSpace(deeplink))
	w.Header().Set("routing-enable", "true")
}

// subRuleInput pulls the request attributes a response rule can test — the
// User-Agent plus the HWID subscription headers.
func subRuleInput(r *http.Request) model.SubRuleInput {
	return model.SubRuleInput{
		UserAgent:   r.Header.Get("User-Agent"),
		DeviceOS:    r.Header.Get("x-device-os"),
		VerOS:       r.Header.Get("x-ver-os"),
		DeviceModel: r.Header.Get("x-device-model"),
	}
}

// subResponse is the format and protocol overrides a subscription request is answered
// with: an explicit ?format= or a rule's format, else the one the User-Agent is detected
// as — upgraded to full Xray configs for Xray-core apps when the operator asked for it,
// the only form in which fragment/noise reach them. rule is the matched rule (nil for
// none), never a blocking one.
func subResponse(query, userAgent string, rule *model.SubRule, set *model.Settings) (string, sub.Overrides) {
	format := strings.ToLower(query)
	if format == "" {
		format = subFormatFor(userAgent)
	}
	var overrides sub.Overrides
	if rule != nil {
		overrides = rule.Protocols
		if rule.Action != model.SubActionAuto {
			return rule.Action, overrides
		}
	}
	if format == "v2ray" && query == "" && set.SubDPI.JSONClients && model.IsXrayCoreClient(userAgent) {
		format = model.SubActionXrayJSON
	}
	return format, overrides
}

// subFormatFor is the format a User-Agent gets with no ?format= and no rule.
func subFormatFor(userAgent string) string {
	ua := strings.ToLower(userAgent)
	// Hiddify 5 and NyameBox ask for Clash but read more lanes from the link list.
	if sub.HiddifyLinkList(userAgent) || sub.NyameBoxLinkList(userAgent) {
		return "v2ray"
	}
	for _, k := range []string{"clash", "mihomo", "stash", "meta"} {
		if strings.Contains(ua, k) {
			return "clash"
		}
	}
	// Official sing-box apps (SFA/SFI/SFM/SFT) want a full sing-box config.
	for _, k := range []string{"sing-box", "sfa/", "sfi/", "sfm/", "sft/"} {
		if strings.Contains(ua, k) {
			return "singbox"
		}
	}
	return "v2ray"
}

// errSubUnavailable marks a subscription that could not be built from a read the panel
// refuses to guess at — currently the per-user access map.
var errSubUnavailable = errors.New("subscription temporarily unavailable")

// subUnavailable answers a subscription the panel would not serve honestly.
//
// It must be a NON-2xx, and that is the whole point. Falling through to the decoy looks
// right and is not: for an extensionless path (which every subscription URL is) the decoy
// answers 200 with its index page — nine of the twelve bundled templates ship no 404.html
// — so a client refreshing would see a SUCCESSFUL fetch whose body parses to zero
// proxies, and a client that replaces its profile on 2xx would wipe the user's servers.
// A 503 is what a static host having a bad moment returns, it stays inside the
// masquerade's own vocabulary (two of the bundled templates are 503 pages), and every
// client treats it as a failed refresh and keeps the config it already has.
func (rt *Router) subUnavailable(w http.ResponseWriter, userID int64, err error) {
	// Logged on BOTH paths: an operator whose users report a broken subscription needs
	// evidence, and the page path used to produce none.
	log.Printf("sub: cannot build subscription for user %d: %v", userID, err)
	w.Header().Set("Content-Length", "0")
	w.Header().Set("Retry-After", "30")
	w.WriteHeader(http.StatusServiceUnavailable)
}

// serveTurnWG hands out one user's WireGuard config for one WireGuard inbound — "<id>.conf",
// id being the inbound; a plain WireGuard inbound also has "<id>.png", the same text in a
// QR. A TURN lane has no QR: a phone takes it from an app's import link, and the file is
// for setting a client up by hand. The inbound must be
// on a server of this user's subscription and the user allowed on it; anything else is
// the decoy.
func (rt *Router) serveTurnWG(w http.ResponseWriter, r *http.Request, u *model.User, set *model.Settings, rest string) {
	name, ext, ok := strings.Cut(rest, ".")
	if !ok || (ext != "conf" && ext != "png") {
		rt.currentDecoy().ServeHTTP(w, r)
		return
	}
	id, err := strconv.ParseInt(name, 10, 64)
	if err != nil || id <= 0 {
		rt.currentDecoy().ServeHTTP(w, r)
		return
	}
	servers, err := rt.subServers(set, u.ID, clientIP(r))
	if err != nil {
		rt.subUnavailable(w, u.ID, err)
		return
	}
	var srv *sub.Server
	var in *model.Inbound
	for i := range servers {
		for j := range servers[i].Custom {
			// The QR is for the plain lane alone: a TURN lane is set up from an app's
			// import link, and a QR of its file would point a phone at a local port.
			if c := &servers[i].Custom[j]; c.ID == id && (c.Protocol == model.InbWireGuard ||
				(c.Protocol == model.InbTurnVK && ext == "conf")) {
				srv, in = &servers[i], c
			}
		}
	}
	if in == nil || !srv.Access.AllowsInbound(in.ID) {
		rt.currentDecoy().ServeHTTP(w, r)
		return
	}
	u, ok = rt.pickTunnelKey(r, u)
	if !ok {
		rt.currentDecoy().ServeHTTP(w, r)
		return
	}
	conf, err := rt.mgr.WireGuardClientConfig(u, srv.Set, in)
	if err != nil {
		rt.currentDecoy().ServeHTTP(w, r)
		return
	}
	rt.serveTunnelConf(w, r, conf, ext, sub.TurnFileName(*in, srv.Set))
}

// serveTunnelConf writes a tunnel config as the file to import or as its QR.
func (rt *Router) serveTunnelConf(w http.ResponseWriter, r *http.Request, conf, ext, fileName string) {
	w.Header().Set("Cache-Control", "no-store")
	if ext == "png" {
		png, err := qrcode.Encode(conf, qrcode.Low, 512)
		if err != nil {
			rt.currentDecoy().ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(png)
		return
	}
	// The file name is what the app shows as the tunnel's name.
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+fileName+`"`)
	_, _ = w.Write([]byte(conf))
}

// serveAWG hands out one user's AmneziaWG config for one server — "<id>.conf" as
// the file the Amnezia apps import, "<id>.png" as the same text in a QR — where
// id is the server (0 = the master, otherwise the node). The server must have the
// lane on and the user must be allowed on it; anything else is the decoy, so the
// URL space confirms nothing about the fleet.
func (rt *Router) serveAWG(w http.ResponseWriter, r *http.Request, u *model.User, set *model.Settings, rest string) {
	name, ext, ok := strings.Cut(rest, ".")
	if !ok || (ext != "conf" && ext != "png") {
		rt.currentDecoy().ServeHTTP(w, r)
		return
	}
	serverID, err := strconv.ParseInt(name, 10, 64)
	if err != nil || serverID < 0 {
		rt.currentDecoy().ServeHTTP(w, r)
		return
	}
	servers, err := rt.subServers(set, u.ID, clientIP(r))
	if err != nil {
		rt.subUnavailable(w, u.ID, err)
		return
	}
	var srv *sub.Server
	for i := range servers {
		if servers[i].Set.ServerID == serverID {
			srv = &servers[i]
			break
		}
	}
	if srv == nil || !srv.Set.AWGEnabled || !srv.Access.AllowsBuiltin(serverID, model.LaneAWG) {
		rt.currentDecoy().ServeHTTP(w, r)
		return
	}
	u, ok = rt.pickTunnelKey(r, u)
	if !ok {
		rt.currentDecoy().ServeHTTP(w, r)
		return
	}
	conf, err := rt.mgr.AWGClientConfig(u, srv.Set)
	if err != nil {
		rt.currentDecoy().ServeHTTP(w, r)
		return
	}
	rt.serveTunnelConf(w, r, conf, ext, sub.AWGFileName(srv.Set))
}

// pickTunnelKey applies ?k= — one of the user's device keys, from the page's key
// picker — to a tunnel config request (AmneziaWG, WireGuard, TURN). None is the main
// key; a key the user does not hold is false.
func (rt *Router) pickTunnelKey(r *http.Request, u *model.User) (*model.User, bool) {
	k := r.URL.Query().Get("k")
	if k == "" {
		return u, true
	}
	id, err := strconv.ParseInt(k, 10, 64)
	if err != nil {
		return nil, false
	}
	key, err := rt.mgr.AWGKeyByID(u.ID, id)
	if err != nil || key == nil {
		return nil, false
	}
	pick := *u
	pick.AWGPick = key
	return &pick, true
}

// awgDeviceName names the key made for a subscription client from what it says
// about itself: the model, else the platform, else the app.
func awgDeviceName(r *http.Request) string {
	for _, v := range []string{
		model.CleanDeviceField(r.Header.Get(model.HeaderDeviceModel)),
		model.CleanDeviceField(r.Header.Get(model.HeaderDeviceOS)),
		model.CleanDeviceApp(r.Header.Get("User-Agent")),
	} {
		if v != "" {
			return v
		}
	}
	return ""
}

// serveTelegramQR draws one user's Telegram proxy link for one server as a QR code —
// "<id>.png", id the server (0 = the master). As with AmneziaWG, a server without the
// lane, or one the user may not use, is the decoy.
func (rt *Router) serveTelegramQR(w http.ResponseWriter, r *http.Request, u *model.User, set *model.Settings, rest string) {
	name, ok := strings.CutSuffix(rest, ".png")
	serverID, err := strconv.ParseInt(name, 10, 64)
	if !ok || err != nil || serverID < 0 {
		rt.currentDecoy().ServeHTTP(w, r)
		return
	}
	servers, err := rt.subServers(set, u.ID, clientIP(r))
	if err != nil {
		rt.subUnavailable(w, u.ID, err)
		return
	}
	for i := range servers {
		s := servers[i].Set
		if s.ServerID != serverID || !link.MTProtoOn(s) || !servers[i].Access.AllowsBuiltin(serverID, model.LaneMTProto) {
			continue
		}
		// The t.me form: any scanner opens it in Telegram, where tg:// is left alone.
		png, err := qrcode.Encode(link.MTProtoWeb(*u, s), qrcode.Medium, 512)
		if err != nil {
			break
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(png)
		return
	}
	rt.currentDecoy().ServeHTTP(w, r)
}

// buildWallet fills the page's wallet block: balance, top-up, renewal switch, the
// promo field and the invite link.
func (rt *Router) buildWallet(b *sub.Billing, u model.User, set *model.Settings, lang i18n.Lang, subURL string) {
	b.WalletPath = subURL
	w, err := rt.mgr.Wallet(u.ID)
	if err != nil {
		return
	}
	if set.WalletEnabled {
		b.Wallet = true
		b.Topup = true
		b.Balance = model.KopText(w.BalanceKop)
		b.AutoRenew = w.AutoRenew
		if plan, err := rt.mgr.Store().GetTariffPlan(u.PlanID); err == nil {
			b.RenewSwitch = !plan.IsFree() && plan.PeriodDays > 0
		}
		if r := rt.mgr.Renewal(set, u); r.PriceKop > 0 {
			when := time.Unix(r.At, 0).In(rt.mgr.Location()).Format("02.01.2006")
			if r.Covered() {
				b.RenewNote = i18n.T(lang, "sub.renewCovered", when, model.KopText(r.PriceKop))
			} else {
				b.RenewNote = i18n.T(lang, "sub.renewShort", model.KopText(r.PriceKop-r.BalanceKop), when)
				b.RenewShort = true
			}
		}
		b.TopupMin, b.TopupMax = set.TopupRange()
		b.TopupHint = i18n.T(lang, "sub.topupHint", b.TopupMin)
		if b.TopupMax < model.WalletTopupCeiling {
			b.TopupHint = i18n.T(lang, "sub.topupHintRange", b.TopupMin, b.TopupMax)
		}
		if w.RefBonusDays > 0 {
			b.BonusDays = i18n.T(lang, "sub.bonusDays", w.RefBonusDays)
		}
	}
	b.Promo = rt.mgr.PromosOfferedTo(u.ID)
	if link := rt.userRefLink(set, u.ID); link != "" {
		b.RefLink = link
		b.RefShare = "https://t.me/share/url?url=" + url.QueryEscape(link) +
			"&text=" + url.QueryEscape(i18n.T(lang, "user.refShareText"))
		b.RefHint = capitalizeFirst(subRefReward(set, lang))
		b.RefStats = i18n.T(lang, "sub.refStats", w.Invited, w.Paying)
		if w.EarnedKop > 0 {
			b.RefStats += " · " + i18n.T(lang, "sub.refEarned", model.KopText(w.EarnedKop))
		}
		rt.buildInvitees(b, u, w.Invited, lang)
	}
}

// userRefLink is the user's invite link to the bot, "" while the referral programme
// or the user bot is off.
func (rt *Router) userRefLink(set *model.Settings, userID int64) string {
	if !set.RefEnabled() || !set.TGUserBotEnabled {
		return ""
	}
	code, err := rt.mgr.RefCode(userID)
	if err != nil || code == "" {
		return ""
	}
	bot := botUsername(context.Background(), set.TGUserBotToken, set.TelegramProxyURL())
	return telegram.UserRefLink(bot, code)
}

// inviteesMax is how many invitees the referral tab lists.
const inviteesMax = 50

// buildInvitees lists who came by the user's link: when they joined, and what their
// payments earned the inviter — or, with days as the reward, only whether they paid.
// What an invitee spent is theirs, not the inviter's, so it is not shown.
func (rt *Router) buildInvitees(b *sub.Billing, u model.User, invited int, lang i18n.Lang) {
	refs, err := rt.mgr.Referrals(u.ID, inviteesMax)
	if err != nil {
		return
	}
	for _, r := range refs {
		line := sub.HistoryLine{Title: r.Name}
		if r.CreatedAt > 0 {
			line.When = i18n.T(lang, "sub.refJoined", time.Unix(r.CreatedAt, 0).In(rt.mgr.Location()).Format("02.01.2006"))
		}
		switch {
		case r.EarnedKop > 0:
			line.Amount, line.In = "+"+model.KopText(r.EarnedKop)+" ₽", true
		case r.PaidRub > 0:
			line.Amount = i18n.T(lang, "sub.refPaid")
		default:
			line.Amount, line.Muted = i18n.T(lang, "sub.refNotPaid"), true
		}
		b.Invitees = append(b.Invitees, line)
	}
	if rest := invited - len(refs); rest > 0 {
		b.InviteesMore = i18n.T(lang, "sub.refMore", rest)
	}
}

// subRefReward says what one paying invitee earns.
func subRefReward(set *model.Settings, lang i18n.Lang) string {
	switch {
	case set.RefMode == model.RefPercent && set.RefFirstOnly:
		return i18n.T(lang, "user.refRewardPercentFirst", set.RefPercent)
	case set.RefMode == model.RefPercent:
		return i18n.T(lang, "user.refRewardPercent", set.RefPercent)
	case set.RefFirstOnly:
		return i18n.T(lang, "user.refRewardDaysFirst", i18n.TN(lang, "sub.periodDays", set.RefDays))
	default:
		return i18n.T(lang, "user.refRewardDays", i18n.TN(lang, "sub.periodDays", set.RefDays))
	}
}

// handleSubWallet serves the page's wallet actions: a top-up, a promo code and the
// renewal switch. Errors come back as JSON — the caller holds the token.
func (rt *Router) handleSubWallet(w http.ResponseWriter, r *http.Request, action string, u model.User, set *model.Settings) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	lang := i18n.FromAcceptLanguage(r.Header.Get("Accept-Language"))
	if !set.BillingEnabled {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": i18n.T(lang, "sub.payUnavailable")})
		return
	}
	ctx := subActorCtx(r, u)
	switch action {
	case "topup":
		var req struct {
			Amount    int    `json:"amount"`
			Provider  string `json:"provider"`
			ReturnURL string `json:"return_url"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		if req.Provider == sub.ManualPayKey ||
			(req.Provider == "" && rt.mgr.ManualPayment() && len(rt.mgr.PaymentMethods()) == 0) {
			_, msg, err := rt.mgr.RequestTopupManual(ctx, lang, u.ID, req.Amount)
			if err != nil {
				writeSubErr(w, err, lang)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"manual": true, "message": msg,
				"image": rt.manualPayImageURL(u, set)})
			return
		}
		topupReturn := sanitizeReturnURL(req.ReturnURL)
		if topupReturn == "" {
			topupReturn = sub.URL(set, u.SubToken)
		}
		order, err := rt.mgr.StartTopup(ctx, lang, u.ID, req.Amount, req.Provider, topupReturn)
		if err != nil {
			writeSubErr(w, err, lang)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"pay_url": order.PayURL})
	case "promo":
		var req struct {
			Code string `json:"code"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		res, err := rt.mgr.RedeemPromo(ctx, u.ID, req.Code)
		if err != nil {
			writeSubErr(w, err, lang)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{
			"message": core.PromoMessage(res, lang, rt.mgr.Location(), func(s string) string { return s }),
		})
	case "autorenew":
		var req struct {
			On bool `json:"on"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		if err := rt.mgr.SetAutoRenew(ctx, u.ID, req.On); err != nil {
			writeSubErr(w, err, lang)
			return
		}
		writeOK(w)
	}
}

// historyMax is how many lines the payment tab's history shows.
const historyMax = 20

// buildHistory lists what came into and went out of the user's money: the balance
// ledger, and the plans paid for wholly with money (those never touch the ledger,
// but a user looking for their payment looks here).
func (rt *Router) buildHistory(u model.User, lang i18n.Lang) []sub.HistoryLine {
	type dated struct {
		at   int64
		line sub.HistoryLine
	}
	loc := rt.mgr.Location()
	when := func(at int64) string { return time.Unix(at, 0).In(loc).Format("02.01.2006 15:04") }
	var all []dated
	if txs, err := rt.mgr.BalanceHistory(u.ID, historyMax); err == nil {
		for _, t := range txs {
			all = append(all, dated{t.CreatedAt, sub.HistoryLine{
				Title: historyTitle(t, lang), When: when(t.CreatedAt),
				Amount: signedRub(t.AmountKop), In: t.AmountKop > 0,
			}})
		}
	}
	if orders, err := rt.mgr.Store().PaidPlanOrdersOffBalance(u.ID, historyMax); err == nil {
		for _, o := range orders {
			method := rt.mgr.ProviderLabel(o.Provider)
			switch o.Provider {
			case "":
				method = rt.mgr.ManualPaymentLabel(lang)
			case model.ExternalPayProvider:
				method = i18n.T(lang, "pay.external")
			}
			all = append(all, dated{o.PaidAt, sub.HistoryLine{
				Title: i18n.T(lang, "sub.txPlanPaid", termTitle(o.PlanName, o.Periods), method), When: when(o.PaidAt),
				Amount: signedRub(-int64(o.AmountRub) * 100),
			}})
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].at > all[j].at })
	if len(all) > historyMax {
		all = all[:historyMax]
	}
	out := make([]sub.HistoryLine, 0, len(all))
	for _, d := range all {
		out = append(out, d.line)
	}
	return out
}

// historyTitle names a ledger line for the user. An operator's note is theirs, not
// the user's to read, so a correction says only which way it went.
func historyTitle(t model.BalanceTx, lang i18n.Lang) string {
	switch t.Kind {
	case model.TxTopup:
		return i18n.T(lang, "sub.txTopup")
	case model.TxPurchase:
		if t.PlanName != "" {
			return i18n.T(lang, "sub.txPurchase", t.PlanName)
		}
		return i18n.T(lang, "sub.txPurchaseAny")
	case model.TxRenew:
		if t.PlanName != "" {
			return i18n.T(lang, "sub.txRenew", t.PlanName)
		}
		return i18n.T(lang, "sub.txRenewAny")
	case model.TxReferral:
		return i18n.T(lang, "sub.txReferral")
	case model.TxPromo:
		return i18n.T(lang, "sub.txPromo", t.PromoCode)
	case model.TxRefund:
		return i18n.T(lang, "sub.txRefund", t.OrderID)
	case model.TxChargeback:
		return i18n.T(lang, "sub.txChargeback", t.OrderID)
	}
	if t.AmountKop > 0 {
		return i18n.T(lang, "sub.txAdminIn")
	}
	return i18n.T(lang, "sub.txAdminOut")
}

// signedRub renders kopecks with their sign: "+50 ₽", "−199 ₽".
func signedRub(kop int64) string {
	if kop < 0 {
		return "−" + model.KopText(-kop) + " ₽"
	}
	return "+" + model.KopText(kop) + " ₽"
}

// writeSubErr answers a subscription-page action that failed. A validation error is
// the user's to read, so it comes in their language; anything else is answered the
// way the panel answers it.
func writeSubErr(w http.ResponseWriter, err error, lang i18n.Lang) {
	var ve *core.ValidationError
	if errors.As(err, &ve) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": core.UserError(err, lang), "code": ve.Code})
		return
	}
	writeManagerErr(w, err)
}

// capitalizeFirst upper-cases the first letter, for a phrase that stands as a sentence.
func capitalizeFirst(s string) string {
	r := []rune(s)
	if len(r) > 0 {
		r[0] = unicode.ToUpper(r[0])
	}
	return string(r)
}

// payButton labels a plan's pay button for a quote: taking it free, paying from the
// balance, renewing, or paying.
func payButton(lang i18n.Lang, q core.PlanQuote, locked bool) string {
	switch {
	case q.TotalRub == 0:
		return i18n.T(lang, "sub.getFree")
	case q.MoneyRub == 0:
		return i18n.T(lang, "sub.payBalance")
	case locked:
		return i18n.T(lang, "sub.renew")
	}
	return i18n.T(lang, "sub.pay")
}

// termTitle is a plan's name with the number of periods bought, when more than one.
func termTitle(plan string, periods int) string {
	if periods > 1 {
		return fmt.Sprintf("%s × %d", plan, periods)
	}
	return plan
}

// handleMiniApp serves the Mini App entrance at /<sub path>/app: the page, the
// Telegram SDK it loads, and the check of Telegram's initData that sends the user
// on to their own page. With the user bot off it is the decoy, like any unknown path.
func handleMiniApp(rt *Router, w http.ResponseWriter, r *http.Request, leaf string) {
	set, err := rt.mgr.Store().GetSettings()
	// It leads to the subscription page: off with it.
	if err != nil || !set.TGUserBotEnabled || strings.TrimSpace(set.TGUserBotToken) == "" || !set.SubPageReachable() {
		rt.currentDecoy().ServeHTTP(w, r)
		return
	}
	lang := i18n.FromAcceptLanguage(r.Header.Get("Accept-Language"))
	switch leaf {
	case "":
		page, err := sub.MiniAppPage(set, lang)
		if err != nil {
			rt.currentDecoy().ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(page)
	case "tg.js":
		js, ok := rt.mgr.TelegramWebAppSDK()
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		if ok {
			w.Header().Set("Cache-Control", "public, max-age=3600")
		} else {
			w.Header().Set("Cache-Control", "no-store")
		}
		_, _ = w.Write(js)
	case "auth":
		if r.Method != http.MethodPost || !subActionAllowed(r) {
			rt.currentDecoy().ServeHTTP(w, r)
			return
		}
		var req struct {
			InitData string `json:"init_data"`
		}
		// Anything that is not Telegram's signed data gets the decoy: this answer must
		// not tell a prober what lives here.
		if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
			rt.currentDecoy().ServeHTTP(w, r)
			return
		}
		tu, start, err := core.VerifyInitData(req.InitData, strings.TrimSpace(set.TGUserBotToken), time.Now())
		if err != nil {
			rt.currentDecoy().ServeHTTP(w, r)
			return
		}
		if tu.Lang != "" {
			lang = i18n.Normalize(tu.Lang)
		}
		res, err := rt.mgr.MiniAppEnter(actor.With(r.Context(), actor.UserSelf(tu.FirstName)), tu, start)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]string{"message": i18n.T(lang, "sub.miniFailed")})
			return
		}
		if res.UserID != 0 {
			if u, err := rt.mgr.Store().GetUser(res.UserID); err == nil && u.SubToken != "" {
				writeJSON(w, http.StatusOK, map[string]string{"url": sub.URL(set, u.SubToken)})
				return
			}
		}
		out := map[string]string{"message": i18n.T(lang, res.Reason)}
		if res.Detail != "" {
			out["message"] = res.Detail
		}
		if name := botUsername(r.Context(), set.TGUserBotToken, set.TelegramProxyURL()); name != "" {
			out["bot"] = "https://t.me/" + name
		}
		writeJSON(w, http.StatusOK, out)
	default:
		rt.currentDecoy().ServeHTTP(w, r)
	}
}
