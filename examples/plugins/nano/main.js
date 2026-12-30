// Nano (XNO) paid straight to the operator's own account. There is no payment
// service in between: no account to open, no fee, no callback and no key in the
// panel. The plugin only reads the account through a public Nano node.
//
// Binding. Every invoice gets its own raw amount (1 XNO = 10^30 raw): the price at
// the operator's rate, rounded up to 0.000001 XNO, plus a random tag below that
// step. No two open invoices share an amount, so a transfer of exactly that amount
// can only pay one invoice; its send block is then claimed in kv so it never pays
// a second one. Calls into a plugin are served one at a time, so the claim cannot
// race. Partial, larger and late transfers never pay an invoice automatically.
//
// Nano sends no callbacks: the panel polls `status` for open orders, and the pay
// page (onHttp) checks too while the payer has it open.

const NODES = { rainstorm: "https://rainstorm.city/api", nanoslo: "https://nanoslo.0x.no/proxy" };
const RAW_PER_XNO = 10n ** 30n;
const STEP = 10n ** 24n; // 0.000001 XNO: amounts are rounded up to this
const GRACE_MS = 10 * 60 * 1000; // a transfer sent this long after expiry still pays
const CHECK_EVERY_MS = 5000; // the node is asked at most this often per invoice
const HISTORY_PAGES = 5;
const PAGE = 100;
const ADDRESS = /^(nano|xrb)_[13][13456789abcdefghijkmnopqrstuwxyz]{59}$/;

// ---- node ------------------------------------------------------------------

function rpc(action, params) {
  // The action is also put in the query string: nodes ignore it, and it lets
  // tests answer each action separately (mocks match by URL prefix).
  const url = (NODES[panel.config.node] || NODES.rainstorm) + "?action=" + action;
  const res = panel.http.fetch(url, { method: "POST", body: Object.assign({ action }, params), timeout_ms: 10000 });
  let j;
  try {
    j = JSON.parse(res.body);
  } catch (_) {
    throw new Error(`Nano node answered ${res.status} to ${action}`);
  }
  if (res.status >= 300 || j.error) throw new Error(`Nano node, ${action}: ${j.error || res.status}`);
  return j;
}

const bare = (a) => String(a || "").replace(/^xrb_/, "nano_");

function account() {
  const a = bare(String(panel.config.account || "").trim());
  if (!ADDRESS.test(a)) throw new Error("the wallet address in the settings is not a Nano address");
  // The checksum is checked by the node once per address.
  if (panel.kv.get("valid/" + a) !== true) {
    if (rpc("validate_account_number", { account: a }).valid !== "1") {
      throw new Error("the wallet address in the settings has a wrong checksum");
    }
    panel.kv.set("valid/" + a, true);
  }
  return a;
}

// ---- amounts ---------------------------------------------------------------

// "75.50" -> [7550n, 100n]; anything that is not a positive decimal is refused.
function rate() {
  const s = String(panel.config.rub_per_xno || "").trim().replace(",", ".");
  const m = /^(\d{1,12})(?:\.(\d{1,12}))?$/.exec(s);
  if (!m) throw new Error("the rate in the settings must be a number of roubles, like 75.50");
  const frac = m[2] || "";
  const num = BigInt(m[1] + frac);
  if (num <= 0n) throw new Error("the rate in the settings must be above zero");
  return [num, 10n ** BigInt(frac.length)];
}

// Whole roubles -> raw, rounded up to STEP: the payer never pays less than the price.
function rawFor(amountRub) {
  const [num, den] = rate();
  const raw = (BigInt(amountRub) * RAW_PER_XNO * den + num - 1n) / num;
  return ((raw + STEP - 1n) / STEP) * STEP;
}

function xno(raw) {
  const r = BigInt(raw);
  const whole = r / RAW_PER_XNO;
  const frac = (r % RAW_PER_XNO).toString().padStart(30, "0").replace(/0+$/, "");
  return frac ? `${whole}.${frac}` : `${whole}`;
}

function randomTag() {
  // 1 .. 999999, times 10^18: below STEP, so the price part stays intact.
  const n = Number.parseInt(panel.crypto.randomHex(4), 16) % 999999;
  return BigInt(n + 1) * 10n ** 18n;
}

// ---- invoices --------------------------------------------------------------

const invKey = (id) => "inv/" + id;
const amtKey = (raw) => "amt/" + raw;

function settle(id, inv, hash) {
  panel.kv.set("blk/" + hash, id);
  inv.paid = hash;
  panel.kv.set(invKey(id), inv);
  panel.kv.delete(amtKey(inv.raw));
  panel.log.info("nano payment received", { invoice: id, order: inv.order_id, block: hash });
}

function close(id, inv) {
  inv.closed = true;
  panel.kv.set(invKey(id), inv);
  panel.kv.delete(amtKey(inv.raw));
}

// Send blocks that paid exactly this amount to our account: those still
// receivable, and those already received (a wallet that receives by itself).
function candidates(acct, inv) {
  const found = [];
  const rec = rpc("receivable", { account: acct, threshold: inv.raw, source: true, sorting: true, count: PAGE });
  const blocks = rec.blocks && typeof rec.blocks === "object" ? rec.blocks : {}; // "" when none
  for (const [hash, v] of Object.entries(blocks)) {
    const amount = typeof v === "object" ? v.amount : v;
    if (amount === inv.raw) found.push(hash);
  }
  const since = Math.floor(inv.created / 1000) - 600;
  let head;
  for (let page = 0; page < HISTORY_PAGES; page++) {
    let h;
    try {
      h = rpc("account_history", Object.assign({ account: acct, count: PAGE, raw: true }, head ? { head } : {}));
    } catch (e) {
      // A new wallet that has never received anything has no history yet: its
      // first payment is still receivable, found above.
      if (/Account not found/.test(String(e.message))) break;
      throw e;
    }
    const entries = Array.isArray(h.history) ? h.history : []; // "" when the account has none
    for (const e of entries) {
      const receive = e.type === "receive" || e.type === "open" || e.subtype === "receive" || e.subtype === "open";
      if (receive && e.amount === inv.raw) found.push(e.link && !/^0+$/.test(e.link) ? e.link : e.source);
    }
    const last = entries[entries.length - 1];
    if (!h.previous || !last || Number(last.local_timestamp || 0) < since) break;
    head = h.previous;
  }
  return found.filter((x) => /^[0-9A-F]{64}$/.test(String(x || "")));
}

function check(id, inv) {
  const acct = bare(inv.account);
  const hashes = [...new Set(candidates(acct, inv))].filter((h) => {
    const owner = panel.kv.get("blk/" + h);
    return owner === undefined || owner === id;
  });
  if (hashes.length === 0) return false;
  const info = rpc("blocks_info", { hashes, json_block: true, source: true });
  for (const h of hashes) {
    const b = (info.blocks || {})[h];
    if (!b || b.confirmed !== "true") continue;
    const c = b.contents || {};
    const to = bare(c.link_as_account || c.destination);
    const send = b.subtype === "send" || c.type === "send";
    const at = Number(b.local_timestamp || 0) * 1000;
    if (!send || to !== acct || b.amount !== inv.raw) continue;
    if (at < inv.created - 60000 || at > inv.expires + GRACE_MS) {
      panel.log.warn("a transfer of an invoice's amount came outside its time", { invoice: id, block: h });
      continue;
    }
    settle(id, inv, h);
    return true;
  }
  return false;
}

// The current state of an invoice; asks the node only when the invoice is open.
function refresh(id) {
  const inv = panel.kv.get(invKey(id));
  if (!inv) return null;
  if (inv.paid || inv.closed) return inv;
  const now = Date.now();
  // Closing requires a successful lookup after the grace period, even if a
  // request just before the deadline found nothing or the last RPC failed.
  const finalCheck = now > inv.expires + GRACE_MS;
  if (!finalCheck && now - (inv.checked || 0) < CHECK_EVERY_MS) return inv;
  if (check(id, inv)) return inv;
  if (finalCheck) {
    close(id, inv);
  } else {
    inv.checked = now;
    panel.kv.set(invKey(id), inv);
  }
  return inv;
}

function result(inv) {
  if (!inv || inv.closed) return { status: "cancelled" };
  if (inv.paid) return { status: "paid", amount_kopecks: inv.amount_kopecks, currency: "RUB" };
  return { status: "pending" };
}

/** @param {string} webhookUrl */
function pageUrl(webhookUrl, id) {
  const base = String(webhookUrl || "").replace(/\/plugin\.[^/]+$/, "");
  if (!/^https?:\/\//.test(base) || base === webhookUrl) throw new Error("the panel has no domain yet: the pay page needs one");
  return `${base}/x/${panel.plugin.id}/pay?i=${id}`;
}

export const payment = {
  /** @param {PaymentCreateRequest} req */
  create(req) {
    const acct = account();
    const rub = Number(req.amount_rub);
    if (!Number.isInteger(rub) || rub <= 0) throw new Error("the amount must be a whole number of roubles above zero");
    const base = rawFor(rub);
    let raw;
    for (let i = 0; i < 20 && !raw; i++) {
      const r = (base + randomTag()).toString();
      if (panel.kv.get(amtKey(r)) === undefined) raw = r;
    }
    if (!raw) throw new Error("could not pick a free amount, try again");
    const id = "n" + panel.crypto.randomHex(8);
    const now = Date.now();
    const minutes = Math.min(Math.max(Number(panel.config.lifetime) || 30, 5), 1440);
    const url = pageUrl(req.webhook_url, id);
    panel.kv.set(invKey(id), {
      raw,
      account: acct,
      amount_kopecks: rub * 100,
      order_id: req.order_id,
      return_url: String(req.return_url || ""),
      created: now,
      expires: now + minutes * 60000,
    });
    panel.kv.set(amtKey(raw), id);
    return { provider_id: id, pay_url: url };
  },

  status(id) {
    return result(refresh(String(id)));
  },

  webhook() {
    throw new Error("Nano sends no callbacks: the panel polls the status");
  },
};

// ---- the pay page ----------------------------------------------------------

const esc = (s) =>
  String(s).replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);

function html(status, lang, title, body) {
  return {
    status,
    headers: { "Content-Type": "text/html; charset=utf-8" },
    body:
      `<!doctype html><html lang="${lang}"><head><meta charset="utf-8">` +
      `<meta name="viewport" content="width=device-width,initial-scale=1">` +
      `<title>${esc(title)}</title><style>` +
      `body{font:16px/1.5 system-ui,sans-serif;max-width:28rem;margin:2rem auto;padding:0 1rem;color:#111}` +
      `code{display:block;word-break:break-all;background:#f4f4f5;padding:.5rem;border-radius:6px;user-select:all}` +
      `img{display:block;width:16rem;height:16rem;margin:1rem auto;image-rendering:pixelated}` +
      `a.btn{display:block;text-align:center;padding:.75rem;border-radius:8px;background:#209ce9;color:#fff;text-decoration:none}` +
      `small{color:#555}</style></head><body><h1>${esc(title)}</h1>${body}</body></html>`,
  };
}

/** @param {HTTPRequest} req */
export function onHttp(req) {
  const lang = /^ru/i.test(String(req.headers["accept-language"] || "")) ? "ru" : "en";
  const t = (k, p) => panel.t(k, p, lang);
  if (req.method !== "GET" || req.path !== "/pay") return { status: 404, body: "not found" };
  const id = String(req.query.i || "");
  const inv = /^n[0-9a-f]{16}$/.test(id) ? refresh(id) : null;
  if (!inv) return html(404, lang, t("title"), `<p>${esc(t("unknown"))}</p>`);
  const back = /^https?:\/\//.test(inv.return_url) ? `<p><a class="btn" href="${esc(inv.return_url)}">${esc(t("back"))}</a></p>` : "";
  if (inv.paid) return html(200, lang, t("title"), `<p>${esc(t("paid"))}</p>${back}`);
  if (inv.closed) return html(200, lang, t("title"), `<p>${esc(t("expired"))}</p>${back}`);
  const retry = `<p><a class="btn" href="?i=${id}">${esc(t("check"))}</a></p>`;
  if (Date.now() >= inv.expires) return html(200, lang, t("title"), `<p>${esc(t("grace"))}</p>${retry}`);
  const amount = xno(inv.raw);
  const uri = `nano:${inv.account}?amount=${inv.raw}`;
  const until = new Date(inv.expires).toISOString().slice(0, 16).replace("T", " ") + " UTC";
  return html(
    200,
    lang,
    t("title"),
    `<p>${esc(t("send", { amount }))}</p>` +
      `<img alt="QR" src="${qrSvgDataUrl(uri)}">` +
      `<p>${esc(t("amount"))}, XNO</p><code>${esc(amount)}</code>` +
      `<p>${esc(t("address"))}</p><code>${esc(inv.account)}</code>` +
      `<p><a class="btn" href="${esc(uri)}">${esc(t("open"))}</a></p>` +
      `<p><small>${esc(t("waiting", { until }))}</small></p>${retry}`,
  );
}

// ---- QR code (byte mode, error correction M, versions 1-10) ----------------
// Enough for a nano: payment URI. Follows ISO/IEC 18004 the way the well-known
// public-domain reference encoders do: function patterns, interleaved
// Reed-Solomon blocks, and the mask with the lowest penalty.

const ECC_PER_BLOCK = [0, 10, 16, 26, 18, 24, 16, 18, 22, 22, 26];
const BLOCKS = [0, 1, 1, 1, 2, 2, 4, 4, 4, 5, 5];

function rawModules(ver) {
  let r = (16 * ver + 128) * ver + 64;
  if (ver >= 2) {
    const n = Math.floor(ver / 7) + 2;
    r -= (25 * n - 10) * n - 55;
    if (ver >= 7) r -= 36;
  }
  return r;
}

const dataCodewords = (ver) => Math.floor(rawModules(ver) / 8) - ECC_PER_BLOCK[ver] * BLOCKS[ver];

function gfMul(x, y) {
  let z = 0;
  for (let i = 7; i >= 0; i--) {
    z = (z << 1) ^ ((z >>> 7) * 0x11d);
    z ^= ((y >>> i) & 1) * x;
  }
  return z;
}

function rsDivisor(degree) {
  const r = new Array(degree).fill(0);
  r[degree - 1] = 1;
  let root = 1;
  for (let i = 0; i < degree; i++) {
    for (let j = 0; j < r.length; j++) {
      r[j] = gfMul(r[j], root);
      if (j + 1 < r.length) r[j] ^= r[j + 1];
    }
    root = gfMul(root, 0x02);
  }
  return r;
}

function rsRemainder(data, divisor) {
  const r = divisor.map(() => 0);
  for (const b of data) {
    const factor = b ^ r.shift();
    r.push(0);
    divisor.forEach((c, i) => (r[i] ^= gfMul(c, factor)));
  }
  return r;
}

function qrMatrix(text) {
  const bytes = Array.from(String(text), (ch) => {
    const c = ch.charCodeAt(0);
    if (c > 126) throw new Error("a payment URI is plain ASCII");
    return c;
  });
  let ver = 1;
  while (ver <= 10 && 4 + (ver < 10 ? 8 : 16) + bytes.length * 8 > dataCodewords(ver) * 8) ver++;
  if (ver > 10) throw new Error("too long for a QR code here");

  const bits = [];
  const put = (val, len) => {
    for (let i = len - 1; i >= 0; i--) bits.push((val >>> i) & 1);
  };
  put(4, 4);
  put(bytes.length, ver < 10 ? 8 : 16);
  bytes.forEach((b) => put(b, 8));
  const cap = dataCodewords(ver) * 8;
  put(0, Math.min(4, cap - bits.length));
  put(0, (8 - (bits.length % 8)) % 8);
  for (let pad = 0xec; bits.length < cap; pad ^= 0xec ^ 0x11) put(pad, 8);
  const data = [];
  for (let i = 0; i < bits.length; i += 8) data.push(parseInt(bits.slice(i, i + 8).join(""), 2));

  const numBlocks = BLOCKS[ver];
  const eccLen = ECC_PER_BLOCK[ver];
  const raw = Math.floor(rawModules(ver) / 8);
  const shortBlocks = numBlocks - (raw % numBlocks);
  const shortLen = Math.floor(raw / numBlocks);
  const divisor = rsDivisor(eccLen);
  const blocks = [];
  for (let i = 0, k = 0; i < numBlocks; i++) {
    const dat = data.slice(k, k + shortLen - eccLen + (i < shortBlocks ? 0 : 1));
    k += dat.length;
    const ecc = rsRemainder(dat, divisor);
    if (i < shortBlocks) dat.push(0);
    blocks.push(dat.concat(ecc));
  }
  const codewords = [];
  for (let i = 0; i < blocks[0].length; i++) {
    blocks.forEach((b, j) => {
      if (i !== shortLen - eccLen || j >= shortBlocks) codewords.push(b[i]);
    });
  }

  const size = ver * 4 + 17;
  const m = Array.from({ length: size }, () => new Array(size).fill(false));
  const fn = Array.from({ length: size }, () => new Array(size).fill(false));
  const set = (x, y, dark) => {
    m[y][x] = dark;
    fn[y][x] = true;
  };
  for (let i = 0; i < size; i++) {
    set(6, i, i % 2 === 0);
    set(i, 6, i % 2 === 0);
  }
  const finder = (x, y) => {
    for (let dy = -4; dy <= 4; dy++) {
      for (let dx = -4; dx <= 4; dx++) {
        const d = Math.max(Math.abs(dx), Math.abs(dy));
        if (x + dx >= 0 && x + dx < size && y + dy >= 0 && y + dy < size) set(x + dx, y + dy, d !== 2 && d !== 4);
      }
    }
  };
  finder(3, 3);
  finder(size - 4, 3);
  finder(3, size - 4);
  if (ver >= 2) {
    const n = Math.floor(ver / 7) + 2;
    const step = Math.ceil((ver * 4 + 4) / (n * 2 - 2)) * 2;
    const pos = [6];
    for (let p = size - 7; pos.length < n; p -= step) pos.splice(1, 0, p);
    for (let i = 0; i < n; i++) {
      for (let j = 0; j < n; j++) {
        if ((i === 0 && j === 0) || (i === 0 && j === n - 1) || (i === n - 1 && j === 0)) continue;
        for (let dy = -2; dy <= 2; dy++) {
          for (let dx = -2; dx <= 2; dx++) set(pos[i] + dx, pos[j] + dy, Math.max(Math.abs(dx), Math.abs(dy)) !== 1);
        }
      }
    }
  }
  const bit = (v, i) => ((v >>> i) & 1) !== 0;
  const format = (mask) => {
    const d = (0 << 3) | mask; // error correction level M is 00
    let rem = d;
    for (let i = 0; i < 10; i++) rem = (rem << 1) ^ ((rem >>> 9) * 0x537);
    const b = ((d << 10) | rem) ^ 0x5412;
    for (let i = 0; i <= 5; i++) set(8, i, bit(b, i));
    set(8, 7, bit(b, 6));
    set(8, 8, bit(b, 7));
    set(7, 8, bit(b, 8));
    for (let i = 9; i < 15; i++) set(14 - i, 8, bit(b, i));
    for (let i = 0; i < 8; i++) set(size - 1 - i, 8, bit(b, i));
    for (let i = 8; i < 15; i++) set(8, size - 15 + i, bit(b, i));
    set(8, size - 8, true);
  };
  format(0);
  if (ver >= 7) {
    let rem = ver;
    for (let i = 0; i < 12; i++) rem = (rem << 1) ^ ((rem >>> 11) * 0x1f25);
    const b = (ver << 12) | rem;
    for (let i = 0; i < 18; i++) {
      const a = size - 11 + (i % 3);
      const c = Math.floor(i / 3);
      set(a, c, bit(b, i));
      set(c, a, bit(b, i));
    }
  }

  let i = 0;
  for (let right = size - 1; right >= 1; right -= 2) {
    if (right === 6) right = 5;
    for (let vert = 0; vert < size; vert++) {
      for (let j = 0; j < 2; j++) {
        const x = right - j;
        const y = ((right + 1) & 2) === 0 ? size - 1 - vert : vert;
        if (!fn[y][x] && i < codewords.length * 8) {
          m[y][x] = bit(codewords[i >>> 3], 7 - (i & 7));
          i++;
        }
      }
    }
  }

  const masks = [
    (x, y) => (x + y) % 2 === 0,
    (x, y) => y % 2 === 0,
    (x, y) => x % 3 === 0,
    (x, y) => (x + y) % 3 === 0,
    (x, y) => (Math.floor(x / 3) + Math.floor(y / 2)) % 2 === 0,
    (x, y) => ((x * y) % 2) + ((x * y) % 3) === 0,
    (x, y) => (((x * y) % 2) + ((x * y) % 3)) % 2 === 0,
    (x, y) => (((x + y) % 2) + ((x * y) % 3)) % 2 === 0,
  ];
  const apply = (k) => {
    for (let y = 0; y < size; y++) for (let x = 0; x < size; x++) if (!fn[y][x] && masks[k](x, y)) m[y][x] = !m[y][x];
  };
  let best = 0;
  let bestScore = Infinity;
  for (let k = 0; k < 8; k++) {
    apply(k);
    format(k);
    const s = penalty(m, size);
    if (s < bestScore) {
      best = k;
      bestScore = s;
    }
    apply(k);
  }
  apply(best);
  format(best);
  return m;
}

function penalty(m, size) {
  let score = 0;
  const addHistory = (run, h) => {
    if (h[0] === 0) run += size;
    h.pop();
    h.unshift(run);
  };
  const count = (h) => {
    const n = h[1];
    const core = n > 0 && h[2] === n && h[3] === n * 3 && h[4] === n && h[5] === n;
    return (core && h[0] >= n * 4 && h[6] >= n ? 1 : 0) + (core && h[6] >= n * 4 && h[0] >= n ? 1 : 0);
  };
  const line = (get) => {
    let color = false;
    let run = 0;
    const h = [0, 0, 0, 0, 0, 0, 0];
    for (let i = 0; i < size; i++) {
      if (get(i) === color) {
        run++;
        if (run === 5) score += 3;
        else if (run > 5) score++;
      } else {
        addHistory(run, h);
        if (!color) score += count(h) * 40;
        color = get(i);
        run = 1;
      }
    }
    if (color) {
      addHistory(run, h);
      run = 0;
    }
    run += size;
    addHistory(run, h);
    score += count(h) * 40;
  };
  for (let y = 0; y < size; y++) line((x) => m[y][x]);
  for (let x = 0; x < size; x++) line((y) => m[y][x]);
  let dark = 0;
  for (let y = 0; y < size; y++) {
    for (let x = 0; x < size; x++) {
      if (m[y][x]) dark++;
      if (x < size - 1 && y < size - 1) {
        const c = m[y][x];
        if (c === m[y][x + 1] && c === m[y + 1][x] && c === m[y + 1][x + 1]) score += 3;
      }
    }
  }
  const total = size * size;
  score += (Math.ceil(Math.abs(dark * 20 - total * 10) / total) - 1) * 10;
  return score;
}

function qrSvgDataUrl(text) {
  const m = qrMatrix(text);
  const size = m.length + 8;
  let path = "";
  m.forEach((row, y) =>
    row.forEach((dark, x) => {
      if (dark) path += `M${x + 4} ${y + 4}h1v1h-1z`;
    }),
  );
  const svg =
    `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 ${size} ${size}" shape-rendering="crispEdges">` +
    `<rect width="${size}" height="${size}" fill="#fff"/><path d="${path}" fill="#000"/></svg>`;
  return "data:image/svg+xml;charset=utf-8," + encodeURIComponent(svg);
}
