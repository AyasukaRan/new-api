package common

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/constant"
)

// NormalizeRequestIngressHost validates an HTTP authority for display matching.
// Callers recording a request keep the original Host; forwarded headers are not
// evidence of the authority that reached this gateway.
func NormalizeRequestIngressHost(value string) string {
	if value == "" || len(value) > 260 || strings.TrimSpace(value) != value {
		return ""
	}
	host, port := value, ""
	if strings.HasPrefix(value, "[") {
		closing := strings.IndexByte(value, ']')
		if closing < 0 {
			return ""
		}
		host = value[1:closing]
		if closing+1 < len(value) {
			var ok bool
			port, ok = strings.CutPrefix(value[closing+1:], ":")
			if !ok || port == "" {
				return ""
			}
		}
		address, err := netip.ParseAddr(host)
		if err != nil || !address.Is6() || address.Zone() != "" {
			return ""
		}
		host = "[" + address.String() + "]"
	} else {
		if strings.ContainsRune(value, ':') {
			var err error
			host, port, err = net.SplitHostPort(value)
			if err != nil || port == "" {
				return ""
			}
		}
		host = strings.TrimSuffix(host, ".")
		if host == "" || len(host) > 253 {
			return ""
		}
		for label := range strings.SplitSeq(host, ".") {
			if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
				return ""
			}
			for _, char := range label {
				if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '-') {
					return ""
				}
			}
		}
		host = strings.ToLower(host)
	}
	if port == "" {
		return host
	}
	for _, char := range port {
		if char < '0' || char > '9' {
			return ""
		}
	}
	number, err := strconv.ParseUint(port, 10, 16)
	if err != nil || number == 0 {
		return ""
	}
	return host + ":" + strconv.FormatUint(number, 10)
}

// ValidateRedirectURL validates that a redirect URL is safe to use.
// It checks that:
//   - The URL is properly formatted
//   - The scheme is either http or https
//   - The domain is in the trusted domains list (exact match or subdomain)
//
// Returns nil if the URL is valid and trusted, otherwise returns an error
// describing why the validation failed.
func ValidateRedirectURL(rawURL string) error {
	// Parse the URL
	parsedURL, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid URL format: %s", err.Error())
	}

	if parsedURL.Scheme != "http" && parsedURL.Scheme != "https" {
		return fmt.Errorf("invalid URL scheme: only http and https are allowed")
	}

	domain := strings.ToLower(parsedURL.Hostname())

	for _, trustedDomain := range constant.TrustedRedirectDomains {
		if domain == trustedDomain || strings.HasSuffix(domain, "."+trustedDomain) {
			return nil
		}
	}

	return fmt.Errorf("domain %s is not in the trusted domains list", domain)
}
