package smbserver

import (
	"bytes"
	"crypto/hmac"
	"testing"
)

func signedTestMessage(sig []byte) []byte {
	msg := make([]byte, 112)
	le.PutUint32(msg[16:], flagSigned)
	le.PutUint64(msg[24:], 3)
	copy(msg[headerSize:], []byte("TREE_CONNECT test body"))
	copy(msg[48:64], sig)
	return msg
}

func TestVerifyRequestSignatureStandardHMAC(t *testing.T) {
	key := bytes.Repeat([]byte{0x11}, 16)
	sess := &session{signingKey: key, sessionKey: key}
	msg := signedTestMessage(nil)
	sig := mac(key, msg)
	copy(msg[48:64], sig)

	ok, compat := verifyRequestSignature(sess, msg)
	if !ok || compat {
		t.Fatalf("standard HMAC: ok=%v compat=%v, want true/false", ok, compat)
	}
	if sess.compatCMAC {
		t.Fatal("standard HMAC pinned the CMAC compatibility mode")
	}
	if !bytes.Equal(sess.mac(msg), sig) {
		t.Fatal("standard HMAC session did not keep HMAC replies")
	}
}

// Regression for the Xiaomi phone trace: SMB 2.1 was negotiated and NTLM did
// not export a new random key, yet the signed TREE_CONNECT was AES-CMAC of the
// zero-signature message under the raw 16-byte NTLM session key.
func TestVerifyRequestSignatureAndroidRawCMACOn21(t *testing.T) {
	key := bytes.Repeat([]byte{0x22}, 16)
	sess := &session{signingKey: key, sessionKey: key, authFlags: 0xa0080207}
	msg := signedTestMessage(nil)
	cm := aesCMAC(key, msg)
	copy(msg[48:64], cm[:])

	ok, compat := verifyRequestSignature(sess, msg)
	if !ok || !compat {
		t.Fatalf("raw CMAC compatibility: ok=%v compat=%v, want true/true", ok, compat)
	}
	if !sess.compatCMAC {
		t.Fatal("successful compatibility verification did not pin the session")
	}
	reply := signedTestMessage(nil)
	reply[0] = 0xfe // response sent by the server is signed through sess.mac
	want := aesCMAC(key, reply)
	got := sess.mac(reply)
	if !bytes.Equal(got, want[:]) {
		t.Fatal("pinned session replies do not use AES-CMAC with the raw NTLM session key")
	}
}

// The compatibility path must also be a complete MAC check: any tampering,
// wrong key, or use of a derived key where the raw key was used is refused.
func TestVerifyRequestSignatureRejectsWrongOrTamperedCMAC(t *testing.T) {
	key := bytes.Repeat([]byte{0x33}, 16)
	other := bytes.Repeat([]byte{0x44}, 16)
	derived := kdf(key, []byte("SMB2AESCMAC\x00"), []byte("SmbSign\x00"))

	for name, signing := range map[string][]byte{"other key": other, "KDF-derived key": derived} {
		t.Run(name, func(t *testing.T) {
			sess := &session{signingKey: key, sessionKey: key}
			msg := signedTestMessage(nil)
			cm := aesCMAC(signing, msg)
			copy(msg[48:64], cm[:])
			if ok, compat := verifyRequestSignature(sess, msg); ok || compat {
				t.Fatalf("accepted wrong CMAC: ok=%v compat=%v", ok, compat)
			}
			if sess.compatCMAC {
				t.Fatal("rejected signature pinned compatibility mode")
			}
		})
	}

	t.Run("tampered after signing", func(t *testing.T) {
		sess := &session{signingKey: key, sessionKey: key}
		msg := signedTestMessage(nil)
		cm := aesCMAC(key, msg)
		copy(msg[48:64], cm[:])
		msg[headerSize+3] ^= 1
		if ok, compat := verifyRequestSignature(sess, msg); ok || compat {
			t.Fatalf("accepted tampered CMAC message: ok=%v compat=%v", ok, compat)
		}
	})
}

// On SMB 3.0 the standard path is CMAC under the KDF-derived signing key.
// It must not be mislabeled as compatibility, while a raw-key CMAC client can
// still be recognised and pinned.
func TestVerifyRequestSignatureSMB3DerivedAndRawCMAC(t *testing.T) {
	raw := bytes.Repeat([]byte{0x55}, 16)
	derived := kdf(raw, []byte("SMB2AESCMAC\x00"), []byte("SmbSign\x00"))

	standard := &session{signingKey: derived, sessionKey: raw, cmac: true}
	msg := signedTestMessage(nil)
	cm := aesCMAC(derived, msg)
	copy(msg[48:64], cm[:])
	if ok, compat := verifyRequestSignature(standard, msg); !ok || compat {
		t.Fatalf("standard SMB3 CMAC: ok=%v compat=%v, want true/false", ok, compat)
	}
	if standard.compatCMAC {
		t.Fatal("standard SMB3 CMAC wrongly pinned raw compatibility mode")
	}

	rawClient := &session{signingKey: derived, sessionKey: raw, cmac: true}
	msg = signedTestMessage(nil)
	cm = aesCMAC(raw, msg)
	copy(msg[48:64], cm[:])
	if ok, compat := verifyRequestSignature(rawClient, msg); !ok || !compat {
		t.Fatalf("SMB3 raw-key CMAC compatibility: ok=%v compat=%v, want true/true", ok, compat)
	}
	if got := rawClient.mac(msg); !hmac.Equal(got, cm[:]) {
		t.Fatal("raw-CMAC compatibility reply was not signed with raw session key")
	}
}

func TestVerifyRequestSignatureHMACStillRejectsWrongFlagOrBody(t *testing.T) {
	key := bytes.Repeat([]byte{0x66}, 16)
	sess := &session{signingKey: key, sessionKey: key}
	msg := signedTestMessage(nil)
	sig := mac(key, msg)
	copy(msg[48:64], sig)
	msg[headerSize] ^= 1
	if ok, compat := verifyRequestSignature(sess, msg); ok || compat {
		t.Fatal("HMAC verification accepted a tampered body")
	}
}
