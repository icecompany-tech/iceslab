package nodematerial

import (
	"crypto/x509"
)

// SANNames returns the certificate's DNS and IP SANs in stable order without
// duplicates, suitable for passing back to IssueRotationCertificate.
func SANNames(cert *x509.Certificate) []string {
	if cert == nil {
		return nil
	}
	out := make([]string, 0, len(cert.DNSNames)+len(cert.IPAddresses))
	seen := make(map[string]struct{}, cap(out))
	for _, name := range cert.DNSNames {
		if name != "" {
			if _, ok := seen[name]; !ok {
				seen[name] = struct{}{}
				out = append(out, name)
			}
		}
	}
	for _, ip := range cert.IPAddresses {
		name := ip.String()
		if _, ok := seen[name]; !ok {
			seen[name] = struct{}{}
			out = append(out, name)
		}
	}
	return out
}
