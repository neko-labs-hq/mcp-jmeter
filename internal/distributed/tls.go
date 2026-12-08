package distributed

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net/http"
	"os"
)

// ServerTLSConfig builds a mutual-TLS server config: server cert/key plus a
// client CA pool. With clientCAFile set, RequireAndVerifyClientCert is used —
// every caller must present a cert signed by that CA. Without it the server
// still terminates TLS but client auth stays bearer-token based.
func ServerTLSConfig(certFile, keyFile, clientCAFile string) (*tls.Config, error) {
	if certFile == "" || keyFile == "" {
		return nil, fmt.Errorf("TLS cert và key đều bắt buộc")
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("load server cert: %w", err)
	}
	cfg := &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	}
	if clientCAFile != "" {
		pool := x509.NewCertPool()
		pem, err := os.ReadFile(clientCAFile)
		if err != nil {
			return nil, fmt.Errorf("read client CA: %w", err)
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("client CA %s chứa không có cert PEM", clientCAFile)
		}
		cfg.ClientCAs = pool
		cfg.ClientAuth = tls.RequireAndVerifyClientCert
	}
	return cfg, nil
}

// ClientTLSConfig builds a mutual-TLS client config: optional client cert/key
// for worker identity; caFile pins the coordinator's CA (required — never
// fall back to system roots to avoid connecting to a public endpoint by mistake).
func ClientTLSConfig(certFile, keyFile, caFile string) (*tls.Config, error) {
	if caFile == "" {
		return nil, fmt.Errorf("CA bundle bắt buộc để verify coordinator")
	}
	pool := x509.NewCertPool()
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("read CA: %w", err)
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("CA %s chứa không có cert PEM", caFile)
	}
	cfg := &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	if certFile != "" || keyFile != "" {
		if certFile == "" || keyFile == "" {
			return nil, fmt.Errorf("client cert và key đều bắt buộc")
		}
		cert, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			return nil, fmt.Errorf("load client cert: %w", err)
		}
		cfg.Certificates = []tls.Certificate{cert}
	}
	return cfg, nil
}

// NewMTLSHTTPClient returns an http.Client bound to the given client identity.
func NewMTLSHTTPClient(certFile, keyFile, caFile string) (*http.Client, error) {
	cfg, err := ClientTLSConfig(certFile, keyFile, caFile)
	if err != nil {
		return nil, err
	}
	return &http.Client{Transport: &http.Transport{TLSClientConfig: cfg}}, nil
}

// ClientCertIdentity extracts the principal identity (URI SAN / CN / DNS SAN)
// from the leaf certificate in a PEM file.
func ClientCertIdentity(certFile string) (string, error) {
	raw, err := os.ReadFile(certFile)
	if err != nil {
		return "", fmt.Errorf("read client cert: %w", err)
	}
	for len(raw) > 0 {
		var blk *pem.Block
		blk, raw = pem.Decode(raw)
		if blk == nil {
			break
		}
		if blk.Type != "CERTIFICATE" {
			continue
		}
		cert, err := x509.ParseCertificate(blk.Bytes)
		if err != nil {
			return "", fmt.Errorf("parse client cert %s: %w", certFile, err)
		}
		return CertIdentity(cert), nil
	}
	return "", fmt.Errorf("client cert %s contains no CERTIFICATE PEM block", certFile)
}
