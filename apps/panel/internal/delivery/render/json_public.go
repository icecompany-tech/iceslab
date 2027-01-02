package render

import (
	"strconv"
)

// The ordinary JSON reply is Fastify's compact JSON.stringify output.
func PublicJSONText(body string) string { return singboxJSONText(body) }

func TelegramSocksURI(host string, port int, username, password string) string {
	return "tg://socks?" + newParams("server", host, "port", strconv.Itoa(port), "user", username, "pass", password).String()
}
