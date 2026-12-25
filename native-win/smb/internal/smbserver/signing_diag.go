package smbserver

import (
	"crypto/hmac"
	"encoding/hex"
	"fmt"
	"strings"
)

// signDiagnostic is called only after a signed request failed verification.
// It reports lengths, flags, and truncated MAC values; it never logs an NTLM
// password, session key, or derived signing key. The extra candidate MACs make
// a non-conforming client's key or coverage mistake visible from its trace.
func (s *session) signDiagnostic(hdr header, msg []byte, got []byte) string {
	if len(got) != 16 || len(msg) < headerSize {
		return "invalid diagnostic input"
	}
	clearFlags := append([]byte(nil), msg...)
	le.PutUint32(clearFlags[16:], le.Uint32(clearFlags[16:])&^flagSigned)
	headerOnly := append([]byte(nil), msg[:headerSize]...)
	headerOnlyClear := append([]byte(nil), headerOnly...)
	le.PutUint32(headerOnlyClear[16:], le.Uint32(headerOnlyClear[16:])&^flagSigned)
	// Some non-conforming clients include the four-byte Direct TCP length in
	// what they sign. Reconstruct it from the message length for comparison.
	frame := make([]byte, 4+len(msg))
	frame[1], frame[2], frame[3] = byte(len(msg)>>16), byte(len(msg)>>8), byte(len(msg))
	copy(frame[4:], msg)

	var parts []string
	add := func(label string, sig []byte) {
		if len(sig) != 16 {
			parts = append(parts, label+"=<unavailable>")
			return
		}
		if hmac.Equal(got, sig) {
			parts = append(parts, label+"=MATCH")
		} else {
			parts = append(parts, label+"="+hex.EncodeToString(sig[:6]))
		}
	}
	add("requestedAlg", s.mac(msg))
	add("hmac-signingKey", mac(s.signingKey, msg))
	add("cmac-signingKey", cmacBytes(s.signingKey, msg))
	add("hmac-signingKeyTail16", mac(s.signingKey, msg)[16:])
	derivedKey := kdf(s.signingKey, []byte("SMB2AESCMAC\x00"), []byte("SmbSign\x00"))
	add("hmac-kdfSigningKey", mac(derivedKey, msg))
	add("cmac-kdfSigningKey", cmacBytes(derivedKey, msg))
	add("hmac-rawSessionKey", mac(s.sessionKey, msg))
	add("cmac-rawSessionKey", cmacBytes(s.sessionKey, msg))
	add("hmac-flagCleared", mac(s.signingKey, clearFlags))
	add("cmac-flagCleared", cmacBytes(s.signingKey, clearFlags))
	add("hmac-headerOnly", mac(s.signingKey, headerOnly))
	add("cmac-headerOnly", cmacBytes(s.signingKey, headerOnly))
	add("hmac-headerOnlyFlagCleared", mac(s.signingKey, headerOnlyClear))
	add("hmac-withFrame", mac(s.signingKey, frame))
	add("cmac-withFrame", cmacBytes(s.signingKey, frame))
	add("hmac-bodyOnly", mac(s.signingKey, msg[headerSize:]))
	if len(s.baseKey) > 0 {
		add("hmac-keyExchangeKey", mac(s.baseKey, msg))
		add("cmac-keyExchangeKey", cmacBytes(s.baseKey, msg))
		add("hmac-keyExchangeKeyTail16", mac(s.baseKey, msg)[16:])
		add("hmac-kdfKeyExchangeKey", mac(kdf(s.baseKey, []byte("SMB2AESCMAC\x00"), []byte("SmbSign\x00")), msg))
		add("cmac-kdfKeyExchangeKey", cmacBytes(kdf(s.baseKey, []byte("SMB2AESCMAC\x00"), []byte("SmbSign\x00")), msg))
		add("hmac-keyExchangeKeyFlagCleared", mac(s.baseKey, clearFlags))
	}
	return fmt.Sprintf("sig-reject remote=%v command=%d messageID=%d msgLen=%d headerFlags=0x%x dialect=0x%04x algCMAC=%v authFlags=0x%08x keyExchange=%v encryptedKeyLen=%d signingKeyLen=%d baseKeyLen=%d actual=%s candidates=[%s] msgHex=%s",
		s.conn.nc.RemoteAddr(), hdr.command, hdr.messageID, len(msg), hdr.flags, s.conn.dialect, s.cmac, s.authFlags,
		s.keyExported, s.encKeyLen, len(s.signingKey), len(s.baseKey), hex.EncodeToString(got[:8]),
		strings.Join(parts, " "), hex.EncodeToString(msg[:min(len(msg), 320)]))
}

// cmacBytes adapts aesCMAC to the diagnostic helper; an invalid key length
// yields nil so the caller can mark the candidate unavailable.
func cmacBytes(key, msg []byte) []byte {
	if len(key) != 16 {
		return nil
	}
	m := aesCMAC(key, msg)
	return m[:]
}
