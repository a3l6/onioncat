package onioncat

// The handshake runs first thing on the stream, before any netstack exists:
//
// server -> client nonce (32 random bytes)
// client -> server client public key (32) | signature (64) | PSK MAC (32)
// server -> client one status byte, only on success
//
// Tor encrypts and proves ownership of onion key. This just authenticates the client

import (
	"bytes"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"io"
	"net"
	"time"
)

const nonceLen = 32
const authTimeout = 30 * time.Second
const statusOK = 0

var errAuth = errors.New("onioncat client failed authentication")

// serverHandshake authenticates the client on a new link and returns its public key.
// psk may be nil and allow may be nil (any key accepted)
func serverHandshake(link net.Conn, onionID string, psk []byte, allow func(ed25519.PublicKey) bool) (ed25519.PublicKey, error) {
	link.SetDeadline(time.Now().Add(authTimeout))
	defer link.SetDeadline(time.Time{})

	nonce := make([]byte, nonceLen)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}

	if _, err := link.Write(nonce); err != nil {
		return nil, err
	}

	var msg [ed25519.PublicKeySize + ed25519.SignatureSize + sha256.Size]byte
	if _, err := io.ReadFull(link, msg[:]); err != nil {
		return nil, err
	}

	pub := ed25519.PublicKey(bytes.Clone(msg[:32]))

	sig := msg[32:96]
	mac := msg[96:]

	if len(psk) > 0 && !hmac.Equal(mac, pskMAC(psk, nonce, pub)) {
		return nil, errAuth
	}

	if !ed25519.Verify(pub, transcript(onionID, nonce), sig) {
		return nil, errAuth
	}

	if allow != nil && !allow(pub) {
		return nil, errAuth
	}

	if _, err := link.Write([]byte{statusOK}); err != nil {
		return nil, err
	}
	return pub, nil
}

func clientHandshake(link net.Conn, onionID string, psk []byte, priv ed25519.PrivateKey) error {
	link.SetDeadline(time.Now().Add(authTimeout))
	defer link.SetDeadline(time.Time{})

	nonce := make([]byte, nonceLen)
	if _, err := io.ReadFull(link, nonce); err != nil {
		return err
	}

	pub := priv.Public().(ed25519.PublicKey)
	msg := make([]byte, 0, ed25519.PublicKeySize+ed25519.SignatureSize+sha256.Size)
	msg = append(msg, pub...)
	msg = append(msg, ed25519.Sign(priv, transcript(onionID, nonce))...)

	if len(psk) > 0 {
		msg = append(msg, pskMAC(psk, nonce, pub)...)
	} else {
		msg = append(msg, make([]byte, sha256.Size)...)
	}

	if _, err := link.Write(msg); err != nil {
		return err
	}

	var status [1]byte
	if _, err := io.ReadFull(link, status[:]); err != nil {
		return errAuth
	}

	return nil
}

func transcript(onionID string, nonce []byte) []byte {
	b := []byte("onioncat-auth-v1\x00")
	b = append(b, onionID...)
	b = append(b, 0)
	return append(b, nonce...)
}

func pskMAC(psk []byte, nonce []byte, pub ed25519.PublicKey) []byte {
	m := hmac.New(sha256.New, psk)
	m.Write([]byte("onioncat-psk-v1\x00"))
	m.Write(nonce)
	m.Write(pub)
	return m.Sum(nil)
}
