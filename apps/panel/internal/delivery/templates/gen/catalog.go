// Package gen contains build-only input and rendering for subscription defaults.
// It deliberately has no dependency on the runtime templates package, so a
// clean checkout can run go generate before defaults.go exists.
package gen

import (
	"bytes"
	"fmt"
	"go/format"
)

type Template struct {
	ID              string
	Type            string
	Name            string
	Body            string
	IsDefault       bool
	IsBuiltIn       bool
	UpdatedAt       string
	CurrentRevision int64
}

const (
	defaultTemplateName     = "Default"
	defaultTemplatesVersion = "2026-10-23T00:00:00.000Z"
	defaultClashBody        = "# The panel fills `proxies` and every group's `proxies` with the nodes.\n" +
		"# `iceslab: { routing: preset }` puts in the DNS, the geo databases and the\n" +
		"# rules of the routing preset in force, ahead of the rules below.\n" +
		"iceslab:\n  routing: preset\nproxies:\nproxy-groups:\n  - name: Auto\n    type: url-test\n    url: http://www.gstatic.com/generate_204\n    interval: 300\nrules:\n  - MATCH,Auto\n"
	defaultSingboxBody   = "{\n  \"iceslab\": { \"routing\": \"preset\" },\n  \"log\": { \"level\": \"info\", \"timestamp\": true },\n  \"inbounds\": [\n    {\n      \"type\": \"tun\",\n      \"tag\": \"tun-in\",\n      \"address\": [\"172.18.0.1/30\", \"fdfe:dcba:9876::1/126\"],\n      \"auto_route\": true,\n      \"strict_route\": false,\n      \"stack\": \"mixed\"\n    }\n  ],\n  \"outbounds\": [\n    { \"type\": \"selector\", \"tag\": \"Auto\", \"outbounds\": [\"direct\"] },\n    { \"type\": \"direct\", \"tag\": \"direct\" }\n  ],\n  \"route\": { \"final\": \"Auto\", \"auto_detect_interface\": true }\n}\n"
	defaultXrayArrayBody = "{\n  \"iceslab\": { \"routing\": \"preset\" },\n  \"log\": { \"loglevel\": \"warning\" },\n  \"inbounds\": [\n    {\n      \"tag\": \"socks-in\",\n      \"port\": 10808,\n      \"listen\": \"127.0.0.1\",\n      \"protocol\": \"socks\",\n      \"settings\": { \"auth\": \"noauth\", \"udp\": true }\n    }\n  ],\n  \"outbounds\": [\n    { \"tag\": \"direct\", \"protocol\": \"freedom\" },\n    { \"tag\": \"block\", \"protocol\": \"blackhole\" }\n  ],\n  \"routing\": {\n    \"rules\": [\n      { \"type\": \"field\", \"protocol\": [\"bittorrent\"], \"outboundTag\": \"direct\" }\n    ]\n  }\n}\n"
	defaultXrayBody      = "{\n  \"iceslab\": { \"routing\": \"preset\" },\n  \"log\": { \"loglevel\": \"warning\" },\n  \"inbounds\": [\n    {\n      \"tag\": \"socks-in\",\n      \"port\": 10808,\n      \"listen\": \"127.0.0.1\",\n      \"protocol\": \"socks\",\n      \"settings\": { \"auth\": \"noauth\", \"udp\": true }\n    }\n  ],\n  \"outbounds\": [\n    { \"tag\": \"direct\", \"protocol\": \"freedom\" },\n    { \"tag\": \"block\", \"protocol\": \"blackhole\" }\n  ],\n  \"routing\": { \"rules\": [] }\n}\n"
)

func Defaults() []Template {
	return []Template{
		{ID: "5a3c0236-0000-4000-8000-000000000001", Type: "mihomo", Name: defaultTemplateName, Body: defaultClashBody, IsDefault: true, IsBuiltIn: true, UpdatedAt: defaultTemplatesVersion, CurrentRevision: 1},
		{ID: "5a3c0236-0000-4000-8000-000000000002", Type: "stash", Name: defaultTemplateName, Body: defaultClashBody, IsDefault: true, IsBuiltIn: true, UpdatedAt: defaultTemplatesVersion, CurrentRevision: 1},
		{ID: "5a3c0236-0000-4000-8000-000000000003", Type: "clash", Name: defaultTemplateName, Body: defaultClashBody, IsDefault: true, IsBuiltIn: true, UpdatedAt: defaultTemplatesVersion, CurrentRevision: 1},
		{ID: "5a3c0236-0000-4000-8000-000000000004", Type: "singbox", Name: defaultTemplateName, Body: defaultSingboxBody, IsDefault: true, IsBuiltIn: true, UpdatedAt: defaultTemplatesVersion, CurrentRevision: 1},
		{ID: "5a3c0236-0000-4000-8000-000000000005", Type: "xray-json-array", Name: defaultTemplateName, Body: defaultXrayArrayBody, IsDefault: true, IsBuiltIn: true, UpdatedAt: defaultTemplatesVersion, CurrentRevision: 1},
		{ID: "5a3c0236-0000-4000-8000-000000000006", Type: "xray-json", Name: defaultTemplateName, Body: defaultXrayBody, IsDefault: true, IsBuiltIn: true, UpdatedAt: defaultTemplatesVersion, CurrentRevision: 1},
	}
}

func RenderDefaults() ([]byte, error) {
	var source bytes.Buffer
	fmt.Fprintln(&source, "// Code generated from Go template defaults; DO NOT EDIT.")
	fmt.Fprintln(&source, "package templates")
	fmt.Fprintln(&source)
	fmt.Fprintln(&source, "func defaults() []Template { return []Template{")
	for _, row := range Defaults() {
		fmt.Fprintf(&source, "\t{ ID: %q, Type: %q, Name: %q, Body: %q, IsDefault: %t, IsBuiltIn: %t, UpdatedAt: %q, CurrentRevision: %d },\n", row.ID, row.Type, row.Name, row.Body, row.IsDefault, row.IsBuiltIn, row.UpdatedAt, row.CurrentRevision)
	}
	fmt.Fprintln(&source, "} }")
	rendered, err := format.Source(source.Bytes())
	if err != nil {
		return nil, fmt.Errorf("format generated defaults: %w", err)
	}
	return rendered, nil
}
