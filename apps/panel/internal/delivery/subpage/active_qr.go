package subpage

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
)

func pendingQR(payload, fallback, note string, low bool) string {
	ecc := ""
	if low {
		ecc = ` data-qr-ecc="low"`
	}
	return `<div class="qbx" data-qr-pending` + pageAttribute("data-qr-text", payload) + ecc +
		`><div class="qbx__fallback"><code class="qbx__text">` + escape(fallback) +
		`</code><span class="qbx__note">` + escape(note) + "</span></div></div>"
}

func awgQR(key string) (string, error) {
	raw, ok := strings.CutPrefix(key, "vpn://")
	if !ok {
		return "", errors.New("invalid AmneziaVPN key prefix")
	}
	compressed, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(raw, "="))
	if err != nil {
		return "", errors.New("invalid AmneziaVPN key encoding")
	}
	// QDataStream: magic, total chunks, chunk index, and a QByteArray.
	chunk := []byte{0x07, 0xc0, 1, 0}
	chunk = binary.BigEndian.AppendUint32(chunk, uint32(len(compressed)))
	chunk = append(chunk, compressed...)
	return base64.RawURLEncoding.EncodeToString(chunk), nil
}

func renderScan(v View, t pageLabels, icons *iconSheet) (string, error) {
	var figures strings.Builder
	vpnAllowed, confAllowed := includeApp(v, "amneziavpn"), includeApp(v, "amneziawg")
	for i, n := range v.AWGNodes {
		figure := func(mode string, on bool, body string) string {
			class := "qrf"
			if on {
				class += " on"
			}
			return "<figure" + pageAttribute("class", class) + pageAttribute("data-target", "awg:"+n.NodeName) +
				pageAttribute("data-app", mode) + ">" + body + "</figure>"
		}
		if n.VPNKey != "" && vpnAllowed {
			payload, err := awgQR(n.VPNKey)
			if err != nil {
				return "", err
			}
			caption := "AmneziaVPN"
			if n.AWG3 {
				caption += "<br><small>" + escape(t.Awg3Client) + "</small>"
			}
			body := pendingQR(payload, n.VPNKey, t.QrNeedsJs, true) + "<figcaption>" + caption + "</figcaption>" +
				`<button class="copyk" type="button"` + pageAttribute("data-key", n.VPNKey) + ">" + escape(t.CopyKey) + "</button>"
			figures.WriteString(figure("vpn", i == 0, body))
		}
		if n.Conf != "" && confAllowed {
			href := pageQuery(v.SubURL, "format=wgconf&node="+pageEncodeComponent(awgNodeID(n))+"&dl=1")
			body := pendingQR(n.Conf, n.Conf, t.QrNeedsJs, false) + "<figcaption>AmneziaWG</figcaption>" +
				`<a class="step-btn"` + pageAttribute("href", href) + ">" + escape(t.DlGet) + "</a>"
			figures.WriteString(figure("conf", i == 0 && (n.VPNKey == "" || !vpnAllowed), body))
		}
	}
	if figures.Len() == 0 {
		return "", nil
	}
	choice, note := "", t.OneTunnel
	if len(v.AWGNodes) > 1 {
		note = t.OneTunnelMany
		glyph := icons.draw("AmneziaWG", "ic")
		selector := icons.draw("selector", "ic ic--sel")
		var options strings.Builder
		for i, n := range v.AWGNodes {
			options.WriteString(platformOption("data-target", "awg:"+n.NodeName, "AmneziaWG · "+n.NodeName, "AmneziaWG", i == 0, icons))
		}
		choice = fmt.Sprintf(`<div class="platform" data-node-picker>
        <button class="platform__btn" type="button" data-node-btn aria-haspopup="listbox" aria-expanded="false">
          %s
          <span data-node-name>%s</span>
          %s
        </button>
        <div class="platform__menu" role="listbox">%s</div>
      </div>`, glyph, escape("AmneziaWG · "+v.AWGNodes[0].NodeName), selector, options.String())
	}
	segmented := ""
	if vpnAllowed && confAllowed {
		segmented = `<div class="seg-group" role="tablist">
      <button class="seg-btn is-on" type="button" role="tab" aria-selected="true" data-app="vpn">AmneziaVPN</button>
      <button class="seg-btn" type="button" role="tab" aria-selected="false" data-app="conf">AmneziaWG</button>
    </div>`
	}
	return fmt.Sprintf(`<section class="card scan" id="scan">
    <div class="install__head">
      <h2 class="install__title">%s</h2>
      %s
    </div>
    <div class="note-strip">%s<div class="note-strip__text">%s</div></div>
    %s
    <div class="qrview">%s</div>
  </section>`, escape(t.ScanTitle), choice, icons.draw("AlertCircle", "ic"), escape(note), segmented, figures.String()), nil
}

func renderTransfer(v View, t pageLabels, icons *iconSheet) string {
	return fmt.Sprintf(`<div class="overlay" data-transfer>
  <div class="modal" role="dialog" aria-modal="true" aria-labelledby="transfer-title">
    <span class="modal__handle" aria-hidden="true"></span>
    <div class="modal__head">
      <div class="modal__col">
        <div class="modal__title" id="transfer-title">%s</div>
        <div class="modal__note">%s</div>
      </div>
      <button class="modal__close" type="button" data-close-transfer aria-label="%s">%s</button>
    </div>
    <div class="qr-plate">%s</div>
    <div class="link-box">
      <div class="link-box__label">%s</div>
      <div class="link-box__value">%s</div>
    </div>
    <button class="modal__copy" type="button" data-copy-modal>%s<span>%s</span></button>
    <div class="modal__warn">%s<span>%s</span></div>
  </div>
</div>`, escape(t.TransferTitle), escape(t.TransferNote), escape(t.Close), icons.draw("x", "ic"),
		pendingQR(v.SubURL, v.SubURL, t.QrNeedsJs, false), escape(t.SubLink), escape(v.SubURL),
		icons.draw("copy", "ic"), escape(t.Copy), icons.draw("alert", "ic"), escape(t.TransferWarn))
}
