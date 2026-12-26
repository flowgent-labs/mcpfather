package mcpconfig

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/url"
	"os"
)

// Customized reports whether the policy changes the TLS connection defaults.
func (c *BackendTLSConfig) Customized() bool {
	return c != nil && (c.Verify != nil && !*c.Verify || c.CACert != "" ||
		c.ClientCert != "" || c.ClientKey != "" || c.ServerName != "")
}

// Build creates the TLS settings for one network hop. HTTPS verifies peer
// certificates by default. Certificate and key settings are local file paths.
func (c *BackendTLSConfig) Build(endpoint string) (*tls.Config, error) {
	if c == nil {
		return nil, nil
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, err
	}
	https := u.Scheme == "https"
	if c.Enabled != nil && *c.Enabled != https {
		return nil, fmt.Errorf("tls.enabled must match the endpoint scheme")
	}
	if !https {
		if c.Customized() {
			return nil, fmt.Errorf("TLS options require an HTTPS endpoint")
		}
		return nil, nil
	}
	config := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		ServerName:         c.ServerName,
		InsecureSkipVerify: c.Verify != nil && !*c.Verify,
	}
	if c.CACert != "" {
		roots, err := x509.SystemCertPool()
		if err != nil || roots == nil {
			roots = x509.NewCertPool()
		}
		pem, err := os.ReadFile(c.CACert)
		if err != nil {
			return nil, fmt.Errorf("load tls.ca_cert: %w", err)
		}
		if !roots.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("tls.ca_cert contains no PEM certificates")
		}
		config.RootCAs = roots
	}
	if (c.ClientCert == "") != (c.ClientKey == "") {
		return nil, fmt.Errorf("tls.client_cert and tls.client_key must be configured together")
	}
	if c.ClientCert != "" {
		cert, err := tls.LoadX509KeyPair(c.ClientCert, c.ClientKey)
		if err != nil {
			return nil, fmt.Errorf("load TLS client key pair: %w", err)
		}
		config.Certificates = []tls.Certificate{cert}
	}
	return config, nil
}
