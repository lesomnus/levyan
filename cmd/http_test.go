package cmd

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lesomnus/otx/log"
	"github.com/lesomnus/xli/cfg/ref"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/serve"
)

// The second listener is served under `server.tls` as the gRPC one is: with a
// certificate it answers TLS and refuses plaintext, and asks for the client
// certificates the gRPC port asks for; with an empty block it is plaintext.
//
// Asked of the listener listenHttp opens itself, since a test server that adds
// TLS of its own would pass over a port that has none.
func TestTheHttpListenerServesTheServersTls(t *testing.T) {
	own := issue(t)
	stranger := issue(t)

	pair := config.TlsConfig{Cert: own.cert, Key: own.key}
	required, optional := pair, pair
	required.ClientCA = own.cert
	optional.ClientCA, optional.ClientCertOptional = own.cert, true

	for name, tc := range map[string]struct {
		tls config.TlsConfig

		// Whether a caller with no certificate of its own is answered.
		anonymous bool
	}{
		"nothing said":                {},
		"a certificate":               {tls: pair, anonymous: true},
		"a client certificate":        {tls: required},
		"a client certificate if any": {tls: optional, anonymous: true},
	} {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)
			addr := serveHealth(t, tc.tls)

			code, _, err := check(t, "http://"+addr, nil)
			x.NoError(err)
			if !tc.tls.Active() {
				x.Equal(http.StatusOK, code, "plaintext, as the gRPC port is")
				_, _, err = check(t, "https://"+addr, client(own))
				x.Error(err, "and nothing else")
				return
			}
			x.Equal(http.StatusBadRequest, code, "plaintext reaches nothing behind the port")

			code, proto, err := check(t, "https://"+addr, client(own, own))
			x.NoError(err)
			x.Equal(http.StatusOK, code)
			x.Equal(2, proto, "HTTP/2, by ALPN")

			// Which is what native gRPC on this port needs.
			cc, err := grpc.NewClient(addr, grpc.WithTransportCredentials(credentials.NewTLS(client(own, own))))
			x.NoError(err)
			defer cc.Close()
			_, err = healthpb.NewHealthClient(cc).Check(t.Context(), &healthpb.HealthCheckRequest{})
			x.NoError(err)

			code, _, err = check(t, "https://"+addr, client(own))
			if tc.anonymous {
				x.NoError(err)
				x.Equal(http.StatusOK, code)
			} else {
				x.Error(err, "a caller with no certificate is refused at the handshake")
			}
			if tc.tls.ClientCA.IsZero() {
				return
			}
			_, _, err = check(t, "https://"+addr, client(own, stranger))
			x.Error(err, "a certificate of nobody's this server knows is refused")
		})
	}
}

// What cannot be served as it was configured is not served: no port is opened
// for it.
func TestTheHttpListenerIsNotOpenedWithoutItsCertificate(t *testing.T) {
	var missing ref.String
	require.NoError(t, missing.SetFile(filepath.Join(t.TempDir(), "missing.pem")))

	for name, c := range map[string]config.TlsConfig{
		"on, and no certificate":     {Enabled: true},
		"a certificate not there":    {Cert: missing, Key: missing},
		"client certificates, alone": {ClientCA: missing},
	} {
		g := grpc.NewServer()
		h, err := (&Server{}).listenHttp(t.Context(), Config{Server: config.ServerConfig{
			Tls: c, Http: config.HttpConfig{Addr: "127.0.0.1:0"},
		}}, g)
		g.Stop()
		require.Error(t, err, name)
		require.Empty(t, h, name)
	}
}

// serveHealth is listenHttp's listener with a health service behind it, and
// where it listens, which it says in the log.
func serveHealth(t *testing.T, c config.TlsConfig) string {
	t.Helper()
	x := require.New(t)

	g := Stop.NewServer()
	healthpb.RegisterHealthServer(g, health.NewServer())

	var said bytes.Buffer
	ctx := log.Into(t.Context(), slog.New(slog.NewJSONHandler(&said, nil)))
	h, err := (&Server{}).listenHttp(ctx, Config{Server: config.ServerConfig{
		Tls: c, Http: config.HttpConfig{Addr: "127.0.0.1:0", AllowWeb: true},
	}}, g)
	x.NoError(err)

	var line struct{ Addr string }
	x.NoError(json.Unmarshal(said.Bytes(), &line))
	x.NotEmpty(line.Addr)

	serving, stop := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- Stop.Serve(serving, serve.Plane{Grpc: g, Http: h}) }()
	t.Cleanup(func() {
		stop()
		require.NoError(t, <-served)
	})

	return line.Addr
}

// issued is a certificate for the loopback, issued by itself: what a server
// presents, what a client does, and the authority that vouches for either.
type issued struct {
	cert, key ref.String
	pair      tls.Certificate
	roots     *x509.CertPool
}

func issue(t *testing.T) issued {
	t.Helper()
	x := require.New(t)

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	x.NoError(err)
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	x.NoError(err)
	tpl := &x509.Certificate{
		SerialNumber:          serial,
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1)},
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, pub, priv)
	x.NoError(err)
	pkcs8, err := x509.MarshalPKCS8PrivateKey(priv)
	x.NoError(err)

	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	key := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})
	pair, err := tls.X509KeyPair(cert, key)
	x.NoError(err)
	roots := x509.NewCertPool()
	x.True(roots.AppendCertsFromPEM(cert))

	return issued{cert: kept(t, cert), key: kept(t, key), pair: pair, roots: roots}
}

// kept is `b` in a file, named as a deployment names one: `${file:…}`.
func kept(t *testing.T, b []byte) ref.String {
	t.Helper()

	p := filepath.Join(t.TempDir(), "pem")
	require.NoError(t, os.WriteFile(p, b, 0o600))
	var v ref.String
	require.NoError(t, v.SetFile(p))
	return v
}

// client is how a caller that knows `server` connects to it, presenting
// `own` -- whoever the server says it takes certificates of, so that one it
// does not know is presented and not kept back.
func client(server issued, own ...issued) *tls.Config {
	c := &tls.Config{RootCAs: server.roots, MinVersion: tls.VersionTLS12}
	if len(own) > 0 {
		c.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			return &own[0].pair, nil
		}
	}
	return c
}

// check is a Connect call through the listener: what it was answered with,
// and the major version of HTTP it was answered over.
func check(t *testing.T, base string, c *tls.Config) (code, proto int, err error) {
	t.Helper()

	tr := &http.Transport{TLSClientConfig: c, ForceAttemptHTTP2: true}
	defer tr.CloseIdleConnections()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/grpc.health.v1.Health/Check", strings.NewReader("{}"))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	res, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return 0, 0, err
	}
	defer res.Body.Close()
	_, err = io.Copy(io.Discard, res.Body)

	return res.StatusCode, res.ProtoMajor, err
}
