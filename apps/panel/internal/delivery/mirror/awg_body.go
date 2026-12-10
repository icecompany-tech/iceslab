package mirror

import (
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
)

type awgPeerKey struct{ userID, profileID string }

func (s Subscriber) awgClient(row subscriptionLine) (render.AWGClient, error) {
	h := row.host
	if h != nil && h.Extra != nil && h.Extra.Kind == "awg-pending" {
		return render.AWGClient{}, ErrAWGProvisioning
	}
	if h == nil || h.Extra == nil || h.Extra.Kind != "amneziawg" {
		return render.AWGClient{}, ErrConfigUnavailable
	}
	ip, ok := s.awgPeers[awgPeerKey{s.User.ID, h.ProfileID}]
	if !ok {
		return render.AWGClient{}, ErrAWGProvisioning
	}
	if ip == "" || h.AWG == nil {
		return render.AWGClient{}, ErrConfigUnavailable
	}
	return render.AWGClient{Profile: h.AWG, Generation3: h.Extra.AWG3, Host: h.Link.Host, Port: h.Link.Port,
		Name: row.name, PrivateKey: s.User.Credentials.AmneziawgPrivateKey, IP: ip}, nil
}

func (s Subscriber) awgJSONFields(row subscriptionLine) (map[string]any, error) {
	c, err := s.awgClient(row)
	if err != nil {
		return nil, err
	}
	fields, err := c.JSONFields()
	if err != nil {
		return nil, ErrConfigUnavailable
	}
	return fields, nil
}

func (s Subscriber) awgBody(rows []subscriptionLine, format, node string) (string, error) {
	selected := selectServer(rows, node)
	if len(selected) == 0 {
		return "", nil
	}
	c, err := s.awgClient(selected[0])
	if err != nil {
		return "", err
	}
	var body string
	switch format {
	case "wgconf":
		body, err = c.WGConf()
	case "amneziavpn":
		body, err = c.VPNLink()
	default:
		return "", ErrConfigUnavailable
	}
	if err != nil {
		return "", ErrConfigUnavailable
	}
	return body, nil
}
