const NODE = "https://rainstorm.city/api?action=";
const ME = "nano_1111111111111111111111111111111111111111111111111111hifc8npp";
const OTHER = "nano_3t6k35gi95xu6tergt6p69ck76ogmitsa8mnijtpxm9fkcm736xtoncuohr3";
const HOOK = "https://vpn.example/s3cr3t/plugin.nano";
const PRICE = 1875000000000000000000000000000n; // 150 RUB at 80 RUB per XNO
const now = () => Math.floor(Date.now() / 1000);

function create(rub) {
  mock.http(NODE + "validate_account_number", { body: { valid: "1" } });
  const r = plugin.call("payment.create", { amount_rub: rub || 150, order_id: 7, description: "Месяц", return_url: "https://vpn.example/sub/abc", webhook_url: HOOK, email: "" });
  return { id: r.provider_id, url: r.pay_url, inv: plugin.kv.get("inv/" + r.provider_id) };
}

function node({ receivable = {}, history = [], blocks = {} }) {
  mock.reset();
  mock.http(NODE + "receivable", { body: { blocks: Object.keys(receivable).length ? receivable : "" } });
  mock.http(NODE + "account_history", { body: { account: ME, history: history.length ? history : "" } });
  mock.http(NODE + "blocks_info", { body: { blocks } });
}

const send = (amount, opts) =>
  Object.assign(
    { amount, confirmed: "true", subtype: "send", local_timestamp: String(now()), contents: { type: "state", link_as_account: ME } },
    opts,
  );
const H1 = "A".repeat(64);
const H2 = "B".repeat(64);

test("a wallet address with a wrong checksum is refused", () => {
  mock.http(NODE + "validate_account_number", { body: { valid: "0" } });
  assert.throws(() => plugin.call("payment.create", { amount_rub: 150, order_id: 1, description: "", return_url: "", webhook_url: HOOK, email: "" }));
});

test("an invoice gets its own amount, rounded up, and a pay page on the panel", () => {
  const { id, url, inv } = create();
  assert.equal(url, "https://vpn.example/s3cr3t/x/nano/pay?i=" + id);
  const raw = BigInt(inv.raw);
  assert.ok(raw > PRICE && raw < PRICE + 10n ** 24n, "price plus a tag below 0.000001 XNO");
  assert.equal(inv.amount_kopecks, 15000);
  assert.equal(inv.account, ME);
  assert.equal(plugin.kv.get("amt/" + inv.raw), id);
});

test("two open invoices of one price never share an amount", () => {
  const a = create().inv.raw;
  const b = create().inv.raw;
  assert.ok(a !== b);
});

test("without a panel domain there is no pay page, so no invoice", () => {
  mock.http(NODE + "validate_account_number", { body: { valid: "1" } });
  assert.throws(() => plugin.call("payment.create", { amount_rub: 150, order_id: 1, description: "", return_url: "", webhook_url: "", email: "" }));
});

test("nothing on the node: pending", () => {
  const { id } = create();
  node({});
  assert.equal(plugin.call("payment.status", id), { status: "pending" });
});

test("the exact amount, confirmed, sent to us: paid, with the order's amount", () => {
  const { id, inv } = create();
  node({ receivable: { [H1]: { amount: inv.raw, source: OTHER } }, blocks: { [H1]: send(inv.raw) } });
  assert.equal(plugin.call("payment.status", id), { status: "paid", amount_kopecks: 15000, currency: "RUB" });
  assert.equal(plugin.kv.get("blk/" + H1), id);
  assert.equal(plugin.kv.get("amt/" + inv.raw), undefined, "the amount is free again");
  const threshold = JSON.parse(mock.calls().find((c) => c.url.startsWith(NODE + "receivable")).body).threshold;
  assert.equal(threshold, inv.raw, "the node is asked only for transfers of at least the amount");
});

test("a paid invoice is not asked about again", () => {
  const { id, inv } = create();
  node({ receivable: { [H2]: { amount: inv.raw, source: OTHER } }, blocks: { [H2]: send(inv.raw) } });
  plugin.call("payment.status", id);
  mock.reset();
  assert.equal(plugin.call("payment.status", id).status, "paid");
  assert.equal(mock.calls().length, 0);
});

test("a block that paid one invoice never pays another", () => {
  const { id, inv } = create();
  node({ receivable: { [H1]: { amount: inv.raw, source: OTHER } }, blocks: { [H1]: send(inv.raw) } });
  assert.equal(plugin.call("payment.status", id), { status: "pending" });
});

test("a different amount does not pay", () => {
  const { id, inv } = create();
  const more = (BigInt(inv.raw) + 1n).toString();
  const h = "C".repeat(64);
  node({ receivable: { [h]: { amount: more, source: OTHER } }, blocks: { [h]: send(more) } });
  assert.equal(plugin.call("payment.status", id), { status: "pending" });
});

test("an unconfirmed block does not pay", () => {
  const { id, inv } = create();
  const h = "D".repeat(64);
  node({ receivable: { [h]: { amount: inv.raw, source: OTHER } }, blocks: { [h]: send(inv.raw, { confirmed: "false" }) } });
  assert.equal(plugin.call("payment.status", id), { status: "pending" });
});

test("a block sent to another account does not pay", () => {
  const { id, inv } = create();
  const h = "E".repeat(64);
  node({ receivable: { [h]: { amount: inv.raw, source: OTHER } }, blocks: { [h]: send(inv.raw, { contents: { type: "state", link_as_account: OTHER } }) } });
  assert.equal(plugin.call("payment.status", id), { status: "pending" });
});

test("a transfer the wallet already received pays too", () => {
  const { id, inv } = create();
  const recv = "F".repeat(64);
  const h = "1".repeat(64);
  node({
    history: [{ type: "state", subtype: "receive", account: OTHER, amount: inv.raw, hash: recv, link: h, local_timestamp: String(now()) }],
    blocks: { [h]: send(inv.raw) },
  });
  assert.equal(plugin.call("payment.status", id).status, "paid");
  assert.equal(plugin.kv.get("blk/" + h), id);
});

test("a new wallet with no history yet is paid by its first, receivable transfer", () => {
  const { id, inv } = create();
  const h = "4".repeat(64);
  mock.reset();
  mock.http(NODE + "receivable", { body: { blocks: { [h]: { amount: inv.raw, source: OTHER } } } });
  mock.http(NODE + "account_history", { body: { error: "Account not found" } });
  mock.http(NODE + "blocks_info", { body: { blocks: { [h]: send(inv.raw) } } });
  assert.equal(plugin.call("payment.status", id).status, "paid");
});

test("an old send of the same amount does not pay a new invoice", () => {
  const { id, inv } = create();
  const h = "2".repeat(64);
  node({ receivable: { [h]: { amount: inv.raw, source: OTHER } }, blocks: { [h]: send(inv.raw, { local_timestamp: String(now() - 3600) }) } });
  assert.equal(plugin.call("payment.status", id), { status: "pending" });
});

test("an expired invoice with nothing paid is cancelled and frees its amount", () => {
  const { id, inv } = create();
  inv.created -= 3 * 3600 * 1000;
  inv.expires = inv.created + 30 * 60000;
  plugin.kv.set("inv/" + id, inv);
  node({});
  assert.equal(plugin.call("payment.status", id), { status: "cancelled" });
  assert.equal(plugin.kv.get("amt/" + inv.raw), undefined);
});

test("the node is asked at most every few seconds for one invoice", () => {
  const { id } = create();
  node({});
  plugin.call("payment.status", id);
  const asked = mock.calls().length;
  plugin.call("payment.status", id);
  assert.equal(mock.calls().length, asked);
});

test("a node error is an error, not an unpaid invoice", () => {
  const { id } = create();
  mock.reset();
  mock.http(NODE + "receivable", { status: 502, body: "bad gateway" });
  assert.throws(() => plugin.call("payment.status", id));
});

test("Nano sends no callbacks, so a webhook is refused", () => {
  assert.throws(() => plugin.call("payment.webhook", { body: "{}", headers: {} }));
});

test("the pay page shows the amount, the address, a nano: link and a QR code", () => {
  const { id, inv } = create();
  node({});
  const r = plugin.call("onHttp", { method: "GET", path: "/pay", query: { i: id }, headers: { "accept-language": "ru-RU" }, body: "", ip: "1.2.3.4" });
  assert.equal(r.status, 200);
  assert.ok(r.body.includes("nano:" + ME + "?amount=" + inv.raw), "the wallet link");
  assert.ok(r.body.includes(ME));
  assert.ok(r.body.includes("1.875"), "the amount in XNO");
  assert.ok(r.body.includes("data:image/svg+xml"), "the QR code");
  assert.ok(r.body.includes('href="?i=' + id + '"'));
  assert.ok(!r.body.includes('http-equiv="refresh"'));
  assert.ok(r.body.includes("Оплата в Nano"), "Russian for a Russian browser");
});

test("the pay page of a paid invoice leads back", () => {
  const { id, inv } = create();
  const h = "3".repeat(64);
  node({ receivable: { [h]: { amount: inv.raw, source: OTHER } }, blocks: { [h]: send(inv.raw) } });
  const r = plugin.call("onHttp", { method: "GET", path: "/pay", query: { i: id }, headers: {}, body: "", ip: "1.2.3.4" });
  assert.ok(r.body.includes("Payment received"));
  assert.ok(r.body.includes('href="https://vpn.example/sub/abc"'));
});

test("an unknown invoice is a 404, and so is any other path", () => {
  assert.equal(plugin.call("onHttp", { method: "GET", path: "/pay", query: { i: "n0000000000000000" }, headers: {}, body: "", ip: "" }).status, 404);
  assert.equal(plugin.call("onHttp", { method: "GET", path: "/other", query: {}, headers: {}, body: "", ip: "" }).status, 404);
});

test("a failed final lookup can be retried immediately without losing a timely payment", () => {
  const { id, inv } = create();
  inv.created -= 41 * 60000;
  inv.expires = inv.created + 30 * 60000;
  plugin.kv.set("inv/" + id, inv);
  mock.reset();
  mock.http(NODE + "receivable", { status: 502, body: "bad gateway" });
  assert.throws(() => plugin.call("payment.status", id));
  assert.equal(plugin.kv.get("amt/" + inv.raw), id);

  const hash = "5".repeat(64);
  node({
    receivable: { [hash]: { amount: inv.raw, source: OTHER } },
    blocks: { [hash]: send(inv.raw, { local_timestamp: String(now() - 720) }) },
  });
  assert.equal(plugin.call("payment.status", id).status, "paid");
});

test("during grace the page offers a status check but no payment instructions", () => {
  const { id, inv } = create();
  inv.created -= 31 * 60000;
  inv.expires = inv.created + 30 * 60000;
  plugin.kv.set("inv/" + id, inv);
  node({});
  const r = plugin.call("onHttp", { method: "GET", path: "/pay", query: { i: id }, headers: {}, body: "", ip: "" });
  assert.ok(r.body.includes('href="?i=' + id + '"'));
  assert.ok(!r.body.includes(ME) && !r.body.includes("nano:") && !r.body.includes("data:image"));
  assert.equal(plugin.call("payment.status", id).status, "pending");
});
