# Panel-side Core Adapters

These TypeScript modules generate connection links and configuration files for VPN clients. The Go agent manages the corresponding server processes. For the Go panel, see [the subscription renderer](../../../panel/internal/delivery/render/).

## Current adapters

| Folder | Wire format it builds |
|---|---|
| [`hysteria/`](./hysteria/) | `hysteria2://...` URI |
| [`xray/`](./xray/) | `vless://...` (VLESS + REALITY + Vision); transports raw / xhttp / ws / gRPC / httpupgrade / kcp; Trojan over REALITY |
| [`amneziawg/`](./amneziawg/) | wg-quick `[Interface]+[Peer]` text |
| [`naive/`](./naive/) | `naive+https://user:pass@host:port?padding=true#name` URI |
| [`shadowsocks/`](./shadowsocks/) | SIP002 `ss://...` URI |
| [`mtproto/`](./mtproto/) | `tg://proxy?...` + `https://t.me/proxy?...` |
| [`mieru/`](./mieru/) | JSON profile + `mieru://...` URI |
| [`tuic/`](./tuic/) | `tuic://...` URI |
| [`anytls/`](./anytls/) | `anytls://...` URI |

Each module exports a `build<Protocol>Uri(...)` function (or `buildAmneziawgClientConfig` for the WG case where there's no URL form).

## How subscriptions are built

The [subscription service](../modules/subscription/) selects the user's enabled inbounds and calls the builder for each protocol. The route returns the endpoints in the format requested by the client.

```
inbounds (DB) ─► subscription.service.ts ─► [per-protocol builders] ─► structured endpoints
                                                                       │
                                                                       ├─► encodePlainList ─► base64
                                                                       ├─► clash.ts        ─► YAML
                                                                       ├─► singbox.ts      ─► JSON
                                                                       ├─► wgconf.ts       ─► .conf
                                                                       └─► xrayjson.ts     ─► JSON
```

## Adding a new wire format

1. Decide whether it's URI-style or full-config. URI builders go in `<protocol>/uri.ts` (see Xray for the canonical example). Config builders go in `<protocol>/<format>.ts` next to it.
2. Extend [`SubscriptionEndpoint`](../modules/subscription/subscription.formats.ts) if the format needs additional fields.
3. Put encoders that combine endpoints into a single file, such as Clash YAML or sing-box JSON, in [`formats/`](../modules/subscription/formats/).
4. Update [the subscription route](../modules/subscription/subscription.routes.ts) if the format has its own `?format=` value.
5. Test the builder alongside its implementation. Add a route test that checks the `Content-Type` and response body.
