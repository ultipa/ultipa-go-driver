package gqldb

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pb "github.com/ultipa/ultipa-go-driver/v6/proto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

type testPKI struct {
	caCertPEM     []byte
	caCert        *x509.Certificate
	caKey         *ecdsa.PrivateKey
	caFile        string
	serverCert    tls.Certificate
	serverLeaf    *x509.Certificate
	clientCertPEM []byte
	clientKeyPEM  []byte
	clientFile    string
	clientKeyFile string
}

func generateTestPKI(t *testing.T, dir, cnPrefix string) *testPKI {
	t.Helper()

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	caTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: cnPrefix + "-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create CA cert: %v", err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatalf("parse CA cert: %v", err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	caFile := filepath.Join(dir, cnPrefix+"-ca.pem")
	if err := os.WriteFile(caFile, caPEM, 0600); err != nil {
		t.Fatalf("write CA file: %v", err)
	}

	// Server certificate signed by CA with 127.0.0.1 and localhost SANs.
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate server key: %v", err)
	}
	serverTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	serverDER, err := x509.CreateCertificate(rand.Reader, serverTemplate, caCert, &serverKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create server cert: %v", err)
	}
	serverLeaf, err := x509.ParseCertificate(serverDER)
	if err != nil {
		t.Fatalf("parse server cert: %v", err)
	}
	serverCertPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverDER})
	serverKeyDER, err := x509.MarshalECPrivateKey(serverKey)
	if err != nil {
		t.Fatalf("marshal server key: %v", err)
	}
	serverKeyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: serverKeyDER})
	serverTLSCert, err := tls.X509KeyPair(serverCertPEM, serverKeyPEM)
	if err != nil {
		t.Fatalf("load server keypair: %v", err)
	}

	// Client certificate signed by CA for mTLS.
	clientKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate client key: %v", err)
	}
	clientTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(3),
		Subject:      pkix.Name{CommonName: cnPrefix + "-client"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	clientDER, err := x509.CreateCertificate(rand.Reader, clientTemplate, caCert, &clientKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create client cert: %v", err)
	}
	clientCertPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: clientDER})
	clientKeyDER, err := x509.MarshalECPrivateKey(clientKey)
	if err != nil {
		t.Fatalf("marshal client key: %v", err)
	}
	clientKeyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: clientKeyDER})

	clientFile := filepath.Join(dir, cnPrefix+"-client.pem")
	clientKeyFile := filepath.Join(dir, cnPrefix+"-client-key.pem")
	if err := os.WriteFile(clientFile, clientCertPEM, 0600); err != nil {
		t.Fatalf("write client cert: %v", err)
	}
	if err := os.WriteFile(clientKeyFile, clientKeyPEM, 0600); err != nil {
		t.Fatalf("write client key: %v", err)
	}

	return &testPKI{
		caCertPEM:     caPEM,
		caCert:        caCert,
		caKey:         caKey,
		caFile:        caFile,
		serverCert:    serverTLSCert,
		serverLeaf:    serverLeaf,
		clientCertPEM: clientCertPEM,
		clientKeyPEM:  clientKeyPEM,
		clientFile:    clientFile,
		clientKeyFile: clientKeyFile,
	}
}

func startTLSFakeNode(t *testing.T, serverTLS *tls.Config) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	node := &fakeNode{isLeader: true}
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(serverTLS)))
	pb.RegisterSessionServiceServer(srv, node)
	pb.RegisterQueryServiceServer(srv, node)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return lis.Addr().String()
}

func TestTLSConfigFromFiles_LoadsCAAndKeyPair(t *testing.T) {
	dir := t.TempDir()
	pki := generateTestPKI(t, dir, "primary")

	cfg, err := TLSConfigFromFiles(pki.clientFile, pki.clientKeyFile, pki.caFile)
	if err != nil {
		t.Fatalf("TLSConfigFromFiles: %v", err)
	}
	if cfg.MinVersion != tls.VersionTLS12 {
		t.Fatalf("expected MinVersion TLS 1.2, got %d", cfg.MinVersion)
	}
	if len(cfg.Certificates) != 1 {
		t.Fatalf("expected 1 client certificate, got %d", len(cfg.Certificates))
	}
	if cfg.RootCAs == nil {
		t.Fatal("expected RootCAs to be populated from caFile")
	}
	if _, err := pki.serverLeaf.Verify(x509.VerifyOptions{
		Roots:   cfg.RootCAs,
		DNSName: "localhost",
	}); err != nil {
		t.Fatalf("server leaf should verify against RootCAs: %v", err)
	}
}

func TestTLSConfigFromFiles_ServerOnlyCA(t *testing.T) {
	dir := t.TempDir()
	pki := generateTestPKI(t, dir, "caonly")

	cfg, err := TLSConfigFromFiles("", "", pki.caFile)
	if err != nil {
		t.Fatalf("TLSConfigFromFiles (CA-only): %v", err)
	}
	if len(cfg.Certificates) != 0 {
		t.Fatalf("expected 0 client certificates in CA-only mode, got %d", len(cfg.Certificates))
	}
	if cfg.RootCAs == nil {
		t.Fatal("expected RootCAs to be populated in CA-only mode")
	}
	if _, err := pki.serverLeaf.Verify(x509.VerifyOptions{
		Roots:   cfg.RootCAs,
		DNSName: "localhost",
	}); err != nil {
		t.Fatalf("server leaf should verify against RootCAs: %v", err)
	}
}

func TestTLSConfigFromFiles_Errors(t *testing.T) {
	dir := t.TempDir()
	pki := generateTestPKI(t, dir, "err")

	badCA := filepath.Join(dir, "bad-ca.pem")
	if err := os.WriteFile(badCA, []byte("not a pem certificate"), 0600); err != nil {
		t.Fatalf("write bad CA: %v", err)
	}

	cases := []struct {
		name     string
		certFile string
		keyFile  string
		caFile   string
		wantSub  string
	}{
		{
			name:    "missing_ca_file",
			caFile:  filepath.Join(dir, "does-not-exist.pem"),
			wantSub: "read CA file",
		},
		{
			name:    "invalid_ca_pem",
			caFile:  badCA,
			wantSub: "valid CA",
		},
		{
			name:     "cert_without_key",
			certFile: pki.clientFile,
			caFile:   pki.caFile,
			wantSub:  "both certFile and keyFile",
		},
		{
			name:    "key_without_cert",
			keyFile: pki.clientKeyFile,
			caFile:  pki.caFile,
			wantSub: "both certFile and keyFile",
		},
		{
			name:     "missing_client_cert",
			certFile: filepath.Join(dir, "missing.pem"),
			keyFile:  pki.clientKeyFile,
			caFile:   pki.caFile,
			wantSub:  "client key pair",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := TLSConfigFromFiles(tc.certFile, tc.keyFile, tc.caFile)
			if err == nil {
				t.Fatalf("expected error, got nil (cfg=%+v)", cfg)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.wantSub)
			}
		})
	}
}

func TestTLSConfigFromFiles_GRPCTLSHandshake(t *testing.T) {
	dir := t.TempDir()
	goodPKI := generateTestPKI(t, dir, "good")
	wrongPKI := generateTestPKI(t, dir, "wrong")

	t.Run("server_only_matching_ca_succeeds", func(t *testing.T) {
		addr := startTLSFakeNode(t, &tls.Config{
			Certificates: []tls.Certificate{goodPKI.serverCert},
			MinVersion:   tls.VersionTLS12,
		})
		tlsCfg, err := TLSConfigFromFiles("", "", goodPKI.caFile)
		if err != nil {
			t.Fatalf("TLSConfigFromFiles: %v", err)
		}
		cfg := NewConfigBuilder().
			Hosts(addr).
			Username("root").
			Password("root").
			TLS(tlsCfg).
			HealthCheckInterval(0).
			Build()
		client, err := NewClient(cfg)
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		t.Cleanup(func() { _ = client.Close() })

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := client.Login(ctx, "root", "root"); err != nil {
			t.Fatalf("Login over TLS with matching CA failed: %v", err)
		}
		if _, err := client.Gql(ctx, "RETURN 1", nil); err != nil {
			t.Fatalf("Gql over TLS with matching CA failed: %v", err)
		}
	})

	t.Run("server_only_wrong_ca_fails", func(t *testing.T) {
		addr := startTLSFakeNode(t, &tls.Config{
			Certificates: []tls.Certificate{goodPKI.serverCert},
			MinVersion:   tls.VersionTLS12,
		})
		tlsCfg, err := TLSConfigFromFiles("", "", wrongPKI.caFile)
		if err != nil {
			t.Fatalf("TLSConfigFromFiles: %v", err)
		}
		cfg := NewConfigBuilder().
			Hosts(addr).
			Username("root").
			Password("root").
			TLS(tlsCfg).
			HealthCheckInterval(0).
			Build()
		client, err := NewClient(cfg)
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		t.Cleanup(func() { _ = client.Close() })

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if _, err := client.Login(ctx, "root", "root"); err == nil {
			t.Fatal("Login over TLS with wrong CA should fail certificate verification")
		}
	})

	t.Run("mtls_matching_client_cert_succeeds_and_missing_fails", func(t *testing.T) {
		clientCAs := x509.NewCertPool()
		clientCAs.AppendCertsFromPEM(goodPKI.caCertPEM)
		addr := startTLSFakeNode(t, &tls.Config{
			Certificates: []tls.Certificate{goodPKI.serverCert},
			ClientAuth:   tls.RequireAndVerifyClientCert,
			ClientCAs:    clientCAs,
			MinVersion:   tls.VersionTLS12,
		})

		// Matching client cert + CA succeeds.
		mtlsCfg, err := TLSConfigFromFiles(goodPKI.clientFile, goodPKI.clientKeyFile, goodPKI.caFile)
		if err != nil {
			t.Fatalf("TLSConfigFromFiles (mTLS): %v", err)
		}
		c1, err := NewClient(NewConfigBuilder().
			Hosts(addr).
			Username("root").
			Password("root").
			TLS(mtlsCfg).
			HealthCheckInterval(0).
			Build())
		if err != nil {
			t.Fatalf("NewClient (mTLS): %v", err)
		}
		t.Cleanup(func() { _ = c1.Close() })

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := c1.Login(ctx, "root", "root"); err != nil {
			t.Fatalf("mTLS Login failed: %v", err)
		}

		// Missing client cert fails when server requires mTLS.
		noClientCfg, err := TLSConfigFromFiles("", "", goodPKI.caFile)
		if err != nil {
			t.Fatalf("TLSConfigFromFiles (no client cert): %v", err)
		}
		c2, err := NewClient(NewConfigBuilder().
			Hosts(addr).
			Username("root").
			Password("root").
			TLS(noClientCfg).
			HealthCheckInterval(0).
			Build())
		if err != nil {
			t.Fatalf("NewClient (no client cert): %v", err)
		}
		t.Cleanup(func() { _ = c2.Close() })

		ctx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel2()
		if _, err := c2.Login(ctx2, "root", "root"); err == nil {
			t.Fatal("mTLS server should reject client without client certificate")
		}
	})
}
