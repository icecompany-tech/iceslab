package render

// ClientLinkOptions extends the v1 unsupported-host marker. Credentials are
// taken from the authorized subscriber only when the link is rendered.
type ClientLinkOptions struct {
	Kind              string  `json:"kind"`
	EntryCascadeID    string  `json:"entryCascadeId,omitempty"`
	XHTTPMode         *string `json:"xhttpMode,omitempty"`
	ServerName        string  `json:"serverName,omitempty"`
	CongestionControl string  `json:"congestionControl,omitempty"`
	MTUText           string  `json:"mtuText,omitempty"`
	MTU               int     `json:"mtu,omitempty"`
	Domain            string  `json:"domain,omitempty"`
	AWG3              bool    `json:"awg3,omitempty"`
}
