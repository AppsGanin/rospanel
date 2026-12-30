# Nano (XNO)

Nano (XNO) paid straight to your own wallet. There is no payment service in between, so you need no merchant
account, pay no fee and keep no key in the panel. Transfers are final in about a second.

Permission: `payments.manage` (a payment method decides which orders are paid). Hosts: `rainstorm.city` and
`nanoslo.0x.no`, two public Nano nodes. The plugin only reads your account through them.

Settings:

- **Wallet address**: your `nano_…` address. Its checksum is checked by the node.
- **Rate**: roubles per 1 XNO. The amount due is computed at this rate and rounded up. Keep it current.
- **Nano node**: which public node to read from.
- **Invoice lifetime**: minutes, 30 by default.

Then switch Nano on in **Settings → Payments**. The panel needs a domain, because the payer is sent to the
plugin's pay page.

How a payment is found:

- Every invoice gets its own amount: the price, rounded up to 0.000001 XNO, plus a random tag below that.
- The pay page shows the amount, the address, a `nano:` link and a QR code. Any Nano wallet opens them.
- `status`, which the panel polls and the payer can check manually, reads the account's receivable and received
  transfers. After expiry the page hides payment instructions, but the status check remains available.
- A send block pays the invoice only if all of these hold:
  - its amount is exactly the invoice's;
  - it is confirmed;
  - it goes to your account;
  - it was made between the invoice's creation and 10 minutes after it expires.
- The block is then claimed, so it never pays a second invoice.
- A partial, larger or late transfer pays nothing automatically. It stays in your wallet, and you settle it by
  hand. A late one is also written to the plugin's log.

Nano sends no callbacks, so the callback address on the method's card is not used.

```sh
rospanel plugin test .
rospanel plugin pack .
```
