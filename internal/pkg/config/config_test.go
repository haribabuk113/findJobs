package config

import (
	"strings"
	"testing"
)

func TestHTTP3CertificateConfig(t *testing.T) {
	t.Setenv("ENVIRONMENT", EnvDev)
	for _, tc := range []struct {
		name, cert, key string
		wantError       bool
	}{
		{name: "disabled"},
		{name: "enabled", cert: "cert.pem", key: "key.pem"},
		{name: "certificate only", cert: "cert.pem", wantError: true},
		{name: "key only", key: "key.pem", wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SERVER_HTTP3_CERT_FILE", tc.cert)
			t.Setenv("SERVER_HTTP3_KEY_FILE", tc.key)
			cfg, err := Load()
			if tc.wantError {
				if err == nil || !strings.Contains(err.Error(), "SERVER_HTTP3_CERT_FILE and SERVER_HTTP3_KEY_FILE") {
					t.Fatalf("Load() error = %v, want incomplete HTTP/3 TLS configuration", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Server.HTTP3CertFile != tc.cert || cfg.Server.HTTP3KeyFile != tc.key {
				t.Fatalf("HTTP/3 TLS paths = %q, %q, want %q, %q", cfg.Server.HTTP3CertFile, cfg.Server.HTTP3KeyFile, tc.cert, tc.key)
			}
		})
	}
}

func TestIAMEndpointHTTPSInProd(t *testing.T) {
	for _, tc := range []struct {
		name      string
		endpoint  string
		wantError bool
	}{
		{"https is ok", "https://iam.example.com", false},
		{"http fails in prod", "http://iam.example.com", true},
		{"empty fails in prod", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Create a prod config with the test endpoint
			prodCfg := &Config{
				Environment: EnvProd,
				IAM:         IAMConfig{Endpoint: tc.endpoint, AppID: "test", Issuer: "https://auth", Audience: "app"},
				Session:     SessionConfig{TokenEncKeys: "kid1:base64key1", IdleTimeout: 168 * 24 * 60 * 60 * 1000000000},
				Database:    DatabaseConfig{Password: "realpassword", SSLMode: "require", MaxConns: 25, MinConns: 2},
			}
			errs := prodCfg.validate()
			hasError := false
			for _, e := range errs {
				if strings.Contains(e.Error(), "IAM_ENDPOINT") {
					hasError = true
					break
				}
			}
			if hasError != tc.wantError {
				t.Errorf("validate() IAM error mismatch: got %v, want %v (errs: %v)", hasError, tc.wantError, errs)
			}
		})
	}
}

func TestIAMEndpointHTTPAllowedInDev(t *testing.T) {
	cfg := &Config{
		Environment: EnvDev,
		IAM:         IAMConfig{Endpoint: "http://localhost:8080", AppID: "test", Issuer: "https://auth", Audience: "app"},
		Session:     SessionConfig{TokenEncKeys: "kid1:base64key1", IdleTimeout: 168 * 24 * 60 * 60 * 1000000000},
		Database:    DatabaseConfig{Password: devDBPassword, SSLMode: "disable", MaxConns: 25, MinConns: 2},
	}
	errs := cfg.validate()
	for _, e := range errs {
		if strings.Contains(e.Error(), "IAM_ENDPOINT") {
			t.Errorf("dev should allow HTTP IAM_ENDPOINT, got: %v", e)
		}
	}
}
