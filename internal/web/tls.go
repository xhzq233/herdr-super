package web

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"sync"
	"time"
)

// certificateReloader serves the newest certificate on disk so an external
// ACME client can renew it without restarting super-web.
type certificateReloader struct {
	certPath, keyPath string

	mutex       sync.Mutex
	certificate *tls.Certificate
	certMod     time.Time
	keyMod      time.Time
}

func newCertificateReloader(certPath, keyPath string) (*certificateReloader, error) {
	reloader := &certificateReloader{certPath: certPath, keyPath: keyPath}
	if _, err := reloader.current(); err != nil {
		return nil, err
	}
	return reloader, nil
}

func (reloader *certificateReloader) tlsConfig() *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"h2", "http/1.1"},
		// Only the certificate's own names are served. Bare-IP clients send no
		// SNI and fail the handshake instead of reaching a mismatched page.
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			certificate, err := reloader.current()
			if err != nil {
				return nil, err
			}
			if hello == nil || hello.ServerName == "" || certificate.Leaf == nil ||
				certificate.Leaf.VerifyHostname(hello.ServerName) != nil {
				return nil, fmt.Errorf("TLS server name %q is not served", tlsServerName(hello))
			}
			return certificate, nil
		},
	}
}

func (reloader *certificateReloader) current() (*tls.Certificate, error) {
	reloader.mutex.Lock()
	defer reloader.mutex.Unlock()
	certInfo, certErr := os.Stat(reloader.certPath)
	keyInfo, keyErr := os.Stat(reloader.keyPath)
	if certErr == nil && keyErr == nil && reloader.certificate != nil &&
		certInfo.ModTime().Equal(reloader.certMod) && keyInfo.ModTime().Equal(reloader.keyMod) {
		return reloader.certificate, nil
	}
	if certErr != nil || keyErr != nil {
		if reloader.certificate != nil {
			return reloader.certificate, nil
		}
		return nil, fmt.Errorf("read TLS certificate: %w", firstError(certErr, keyErr))
	}
	certificate, err := tls.LoadX509KeyPair(reloader.certPath, reloader.keyPath)
	if err != nil {
		// A renewal may be mid-write; keep serving the last good pair.
		if reloader.certificate != nil {
			return reloader.certificate, nil
		}
		return nil, fmt.Errorf("load TLS certificate: %w", err)
	}
	if certificate.Leaf == nil && len(certificate.Certificate) > 0 {
		if leaf, parseErr := x509.ParseCertificate(certificate.Certificate[0]); parseErr == nil {
			certificate.Leaf = leaf
		}
	}
	reloader.certificate = &certificate
	reloader.certMod = certInfo.ModTime()
	reloader.keyMod = keyInfo.ModTime()
	return reloader.certificate, nil
}

func firstError(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func tlsServerName(hello *tls.ClientHelloInfo) string {
	if hello == nil {
		return ""
	}
	return hello.ServerName
}
