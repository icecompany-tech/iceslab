package render

// BuildXrayJSON places the subscriber's compatible Xray endpoints in one
// configuration. Routing rules and the balancer refer to the allocated tags.
func BuildXrayJSON(endpoints []ConfigEndpoint, opts ConfigOptions) (string, error) {
	return buildXraySingle(endpoints, opts, false)
}

// BuildXKeen renders the Xray sections managed by the subscription. The
// router owns its logging and inbounds.
func BuildXKeen(endpoints []ConfigEndpoint, opts ConfigOptions) (string, error) {
	return buildXraySingle(endpoints, opts, true)
}

func buildXraySingle(endpoints []ConfigEndpoint, opts ConfigOptions, forRouter bool) (string, error) {
	f, err := prepareXrayFrame(opts, false)
	if err != nil {
		return "", err
	}
	tagOf := newConfigTagger()
	var tags []string
	var outbounds []any
	for _, e := range endpoints {
		if e.Protocol != "xray" || !e.TransportServed("xrayjson") {
			continue
		}
		tag := tagOf(e, "proxy-"+configEndpointID(e))
		tags = append(tags, tag)
		outbounds = append(outbounds, xrayProxy(e, tag, opts.TLSFragment))
	}
	var first string
	var target frameField
	if len(tags) > 0 {
		first = tags[0]
		target = frameField{"outboundTag", first}
	}
	var balancer, observatory frameObject
	if len(tags) >= 2 && opts.Bundle == "balancer" {
		target = frameField{"balancerTag", "balancer-auto"}
		balancer = frameObject{{"tag", "balancer-auto"}, {"selector", tags}, {"strategy", frameObject{{"type", "leastPing"}}}}
		observatory = frameObject{{"subjectSelector", tags}, {"probeURL", "https://www.gstatic.com/generate_204"}, {"probeInterval", "300s"}}
	}
	root := f.root
	if forRouter {
		root = root.without("log", "inbounds")
	}
	cfg := xrayFillFrame(f, root, outbounds, len(tags) > 0 && opts.TLSFragment, first, target, balancer)
	if observatory != nil {
		cfg.set("observatory", observatory)
	}
	return encodeFrameObject(cfg)
}

// BuildXrayJSONArray emits a standalone configuration per supported endpoint.
// The caller has expanded cascade entries and applied subscriber/format access.
// Each element is serialized before constructing the next one.
func BuildXrayJSONArray(endpoints []ConfigEndpoint, opts ConfigOptions) (string, error) {
	if opts.Frame != nil && opts.Frame.format != "xrayjson-array" {
		return "", errXrayFrameMismatch
	}
	var f xrayConfigFrame
	var err error
	var w frameWriter
	w.put("[")
	count := 0
	for _, e := range endpoints {
		isXray := e.Protocol == "xray"
		if (!isXray || !e.TransportServed("xrayjson")) && e.Protocol != "hysteria" {
			continue
		}
		if count == 0 {
			f, err = prepareXrayFrame(opts, true)
			if err != nil {
				return "", err
			}
		}
		tag := "proxy-" + configEndpointID(e)
		fragment := isXray && opts.TLSFragment
		var primary frameObject
		if isXray {
			primary = xrayProxy(e, tag, fragment)
		} else {
			primary, err = xrayHysteria(e, tag)
			if err != nil {
				return "", err
			}
		}
		name := e.Link.Name
		if e.RouteLabel != nil {
			name = *e.RouteLabel
		}
		root := frameObject{{"remarks", name}}
		if e.ServerDescription != "" {
			meta, _ := f.root.value("meta").(frameObject)
			meta = meta.without()
			meta.set("serverDescription", e.ServerDescription)
			root.set("meta", meta)
			root = append(root, f.root.without("remarks", "meta")...)
		} else {
			root = append(root, f.root.without("remarks")...)
		}
		cfg := xrayFillFrame(f, root, []any{primary}, fragment, tag, frameField{"outboundTag", tag}, nil)
		if count > 0 {
			w.put(",")
		}
		w.line(1)
		w.object(cfg, 1)
		if w.err != nil {
			return "", w.err
		}
		count++
	}
	if count > 0 {
		w.line(0)
	}
	w.put("]")
	return w.document()
}
