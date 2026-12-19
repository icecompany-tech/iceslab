// Package subpage holds the public data and presentation of the subscription page.
package subpage

import "time"

type View struct {
	BrandTitle string     `json:"brandTitle"`
	Lang       string     `json:"lang"`
	SubURL     string     `json:"subUrl,omitempty"`
	SupportURL string     `json:"supportUrl,omitempty"`
	User       User       `json:"user"`
	AppIDs     *[]string  `json:"appIds,omitempty"`
	DeadTexts  *DeadTexts `json:"deadTexts,omitempty"`
	Endpoints
	Now time.Time `json:"-"`
}

type User struct {
	Username          string     `json:"username"`
	Status            string     `json:"status"`
	ExpireAt          *time.Time `json:"expireAt"`
	TrafficLimitBytes *int64     `json:"trafficLimitBytes"`
	TrafficUsedBytes  int64      `json:"trafficUsedBytes"`
}

type DeadTexts struct {
	Expired  *LocalizedText `json:"expired,omitempty"`
	Limited  *LocalizedText `json:"limited,omitempty"`
	Disabled *LocalizedText `json:"disabled,omitempty"`
}
type LocalizedText struct {
	RU string `json:"ru,omitempty"`
	EN string `json:"en,omitempty"`
}

type Endpoints struct {
	Protocols       []string        `json:"protocols"`
	ProtocolSwitch  *ProtocolSwitch `json:"protocolSwitch,omitempty"`
	CarriedFormats  []string        `json:"carriedFormats"`
	AWGNodes        []AWGNode       `json:"awgNodes,omitempty"`
	MTProtoNodes    []MTProtoNode   `json:"mtprotoNodes,omitempty"`
	TelegramProxies []TelegramProxy `json:"telegramProxies,omitempty"`
	OutlineNodes    []OutlineNode   `json:"outlineNodes,omitempty"`
}

type ProtocolSwitch struct {
	Available []string `json:"available"`
	Selected  []string `json:"selected"`
}
type AWGNode struct {
	NodeName string `json:"nodeName"`
	ID       string `json:"id"`
	Conf     string `json:"conf,omitempty"`
	VPNKey   string `json:"vpnKey,omitempty"`
	AWG3     bool   `json:"awg3,omitempty"`
}
type MTProtoNode struct {
	NodeName string `json:"nodeName"`
	URI      string `json:"uri"`
	TmeURI   string `json:"tmeUri"`
}
type TelegramProxy struct {
	NodeName string `json:"nodeName"`
	Kind     string `json:"kind"`
	TgURI    string `json:"tgUri,omitempty"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username"`
	Password string `json:"password"`
}
type OutlineNode struct {
	NodeName string `json:"nodeName"`
	Key      string `json:"key"`
}
