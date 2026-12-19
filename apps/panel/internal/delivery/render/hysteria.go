package render

import "strconv"

// HysteriaOptions contains just the client-facing options selected by the
// publisher. The subscriber password is read separately for each request.
type HysteriaOptions struct {
	ObfsPassword string `json:"obfsPassword,omitempty"`
	UpMbps       string `json:"upMbps,omitempty"`
	DownMbps     string `json:"downMbps,omitempty"`
	PortRange    string `json:"portRange,omitempty"`
	PinSHA256    string `json:"pinSHA256,omitempty"`
}

func (o HysteriaOptions) URI(host string, port int, password, name string) string {
	p := newParams("sni", host)
	if o.ObfsPassword != "" {
		p.set("obfs", "salamander")
		p.set("obfs-password", o.ObfsPassword)
	}
	if o.UpMbps != "" {
		p.set("upmbps", o.UpMbps)
	}
	if o.DownMbps != "" {
		p.set("downmbps", o.DownMbps)
	}
	if o.PortRange != "" {
		p.set("mport", o.PortRange)
	}
	if o.PinSHA256 != "" {
		p.set("insecure", "1")
		p.set("pinSHA256", o.PinSHA256)
	}
	return "hysteria2://" + EncodeURIComponent(password) + "@" + host + ":" + strconv.Itoa(port) + "/?" + p.String() + "#" + EncodeURIComponent(name)
}
