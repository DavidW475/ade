// Package accounttest provides a software passkey (WebAuthn authenticator with ES256 and
// attestation "none") for tests.
package accounttest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"

	"github.com/fxamacker/cbor/v2"
	"github.com/go-webauthn/webauthn/protocol"
)

// Authenticator is a software passkey for one RP ID.
type Authenticator struct {
	RPID   string
	Origin string
	key    *ecdsa.PrivateKey
	id     []byte
	// User is the user handle it was registered for.
	User  []byte
	count uint32
}

// New creates a passkey.
func New(rpID, origin string) *Authenticator {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	return &Authenticator{RPID: rpID, Origin: origin, key: key, id: id}
}

var b64 = base64.RawURLEncoding

func (a *Authenticator) clientData(typ string, challenge protocol.URLEncodedBase64) []byte {
	data, _ := json.Marshal(map[string]any{"type": typ, "challenge": b64.EncodeToString(challenge), "origin": a.Origin, "crossOrigin": false})
	return data
}

func (a *Authenticator) authData(flags byte, attested []byte) []byte {
	h := sha256.Sum256([]byte(a.RPID))
	out := append([]byte{}, h[:]...)
	out = append(out, flags)
	out = binary.BigEndian.AppendUint32(out, a.count)
	return append(out, attested...)
}

// Register answers navigator.credentials.create with the options of a ceremony.
func (a *Authenticator) Register(c *protocol.CredentialCreation) ([]byte, error) {
	switch id := c.Response.User.ID.(type) {
	case []byte:
		a.User = id
	case protocol.URLEncodedBase64:
		a.User = id
	case string: // after a JSON round trip
		u, err := b64.DecodeString(id)
		if err != nil {
			return nil, err
		}
		a.User = u
	default:
		return nil, fmt.Errorf("user ID of type %T", id)
	}
	x, y := a.key.X.FillBytes(make([]byte, 32)), a.key.Y.FillBytes(make([]byte, 32))
	cose, err := cbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: x, -3: y})
	if err != nil {
		return nil, err
	}
	attested := make([]byte, 16)                                          // AAGUID
	attested = binary.BigEndian.AppendUint16(attested, uint16(len(a.id))) //nolint:gosec // G115: 16 bytes
	attested = append(append(attested, a.id...), cose...)
	obj, err := cbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": a.authData(0x45, attested)})
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{
		"id": b64.EncodeToString(a.id), "rawId": b64.EncodeToString(a.id), "type": "public-key",
		"response": map[string]string{
			"clientDataJSON":    b64.EncodeToString(a.clientData("webauthn.create", c.Response.Challenge)),
			"attestationObject": b64.EncodeToString(obj),
		},
	})
}

// Login answers navigator.credentials.get with the options of a ceremony.
func (a *Authenticator) Login(c *protocol.CredentialAssertion) ([]byte, error) {
	a.count++
	ad := a.authData(0x05, nil)
	cd := a.clientData("webauthn.get", c.Response.Challenge)
	h := sha256.Sum256(cd)
	digest := sha256.Sum256(append(append([]byte{}, ad...), h[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, a.key, digest[:])
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{
		"id": b64.EncodeToString(a.id), "rawId": b64.EncodeToString(a.id), "type": "public-key",
		"response": map[string]string{
			"clientDataJSON": b64.EncodeToString(cd), "authenticatorData": b64.EncodeToString(ad),
			"signature": b64.EncodeToString(sig), "userHandle": b64.EncodeToString(a.User),
		},
	})
}
