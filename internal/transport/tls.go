package transport

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/thinkingl/remote_anything_anywhere/internal/identity"
)

// ALPN is the application protocol for node-to-node connections. It is a
// constant today; the markerless profile (design §6.7) will replace it with an
// opaque outer layer and no ALPN at all.
const ALPN = "raa/1"

// certLifetime is deliberately long: these certificates are self-signed
// identities, not PKI artifacts, and rotating them on a schedule would create
// churn without adding trust.
const certLifetime = 10 * 365 * 24 * time.Hour

// localCertificate builds a self-signed Ed25519 certificate for id.
//
// The certificate is only a container for the public key: peers do not consult
// any CA, they verify that the key derives the claimed node_id.
func localCertificate(id *identity.Identity) (tls.Certificate, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("transport: certificate serial: %w", err)
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: id.ID.Raw(), Organization: []string{"Remote Anything Anywhere"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(certLifetime),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, id.Public, id.Private)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("transport: create certificate: %w", err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: id.Private}, nil
}

// peerKey extracts the Ed25519 key a peer presented during the TLS handshake.
func peerKey(state tls.ConnectionState) (ed25519.PublicKey, error) {
	if len(state.PeerCertificates) != 1 {
		return nil, errors.New("transport: peer must present exactly one certificate")
	}
	pub, ok := state.PeerCertificates[0].PublicKey.(ed25519.PublicKey)
	if !ok || len(pub) != ed25519.PublicKeySize {
		return nil, errors.New("transport: peer certificate does not carry an Ed25519 key")
	}
	return pub, nil
}

// verifyPeerCertificate runs during the TLS handshake. It only checks that the
// certificate is structurally usable; binding the key to a node_id happens in
// the application handshake, where the claimed id is available.
func verifyPeerCertificate(rawCerts [][]byte, _ [][]*x509.Certificate) error {
	if len(rawCerts) != 1 {
		return errors.New("transport: expected exactly one peer certificate")
	}
	cert, err := x509.ParseCertificate(rawCerts[0])
	if err != nil {
		return fmt.Errorf("transport: parse peer certificate: %w", err)
	}
	if cert.PublicKeyAlgorithm != x509.Ed25519 {
		return errors.New("transport: peer certificate is not Ed25519")
	}
	if _, ok := cert.PublicKey.(ed25519.PublicKey); !ok {
		return errors.New("transport: peer certificate has an unexpected key type")
	}
	return nil
}

func serverTLS(id *identity.Identity) (*tls.Config, error) {
	cert, err := localCertificate(id)
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		Certificates:          []tls.Certificate{cert},
		ClientAuth:            tls.RequireAnyClientCert,
		VerifyPeerCertificate: verifyPeerCertificate,
		MinVersion:            tls.VersionTLS13,
		NextProtos:            []string{ALPN},
	}, nil
}

func clientTLS(id *identity.Identity) (*tls.Config, error) {
	cert, err := localCertificate(id)
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		// There is no CA to verify against: authenticity comes from the node
		// id bound to the key in the application handshake.
		InsecureSkipVerify:    true,
		Certificates:          []tls.Certificate{cert},
		VerifyPeerCertificate: verifyPeerCertificate,
		MinVersion:            tls.VersionTLS13,
		NextProtos:            []string{ALPN},
	}, nil
}
