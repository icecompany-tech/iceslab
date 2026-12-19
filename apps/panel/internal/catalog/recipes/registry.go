package recipes

// These IDs are the pinned recipe snapshot used by the Fastify registry.
// Operator-owned recipes are added from the database below.
func pinnedRecipeIDs() map[string]struct{} {
	return map[string]struct{}{
		"awg-default": {}, "awg-iran": {}, "telegram-http": {}, "hysteria-default": {},
		"hysteria-salamander": {}, "mieru-default": {}, "mtproto-default": {}, "naive-default": {},
		"ss-2022-blake3": {}, "telegram-socks5": {}, "telegram-web-tproxy-websocket": {},
		"xray-trojan-reality": {}, "xray-reality-grpc-ru": {}, "xray-reality-vision-raw": {},
		"xray-reality-xhttp": {}, "anytls-default-padding": {}, "singbox-hysteria-clean": {},
		"singbox-hysteria-salamander": {}, "singbox-ss-2022-blake3": {}, "shadowtls-v3-bing": {},
		"tuic-bbr": {}, "singbox-vless-reality-vision": {},
	}
}
