package main

// probe.go is a small independent SMB 2.1 client used by `pengpai-smbd -probe`.
//
// The original provider verified its private SMB endpoint by running
// `smbclient //127.0.0.1/XiaomiStorage -p <port> -m SMB3 -U <user> -c ls`.
// smbclient is not part of Windows. This probe is the replacement readiness
// check: it connects to 127.0.0.1:<port>, negotiates SMB 2.1, authenticates
// with NTLMv2 exactly as the configured account, verifies the response
// signature and opens the configured share as a disk tree. Exit status 0
// means an SMB client holding those credentials can reach that share right
// now; any failure is non-zero.
//
// It deliberately sends bare NTLMSSP (the server accepts that as well as
// SPNEGO) so the probe stays a few hundred lines with no extra dependency.

import (
	"bytes"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"pengpai-smbd/internal/smbserver"
)

var le = binary.LittleEndian

const (
	smb2CmdNegotiate    = 0
	smb2CmdSessionSetup = 1
	smb2CmdTreeConnect  = 3

	smb2HeaderSize   = 64
	smb2FlagResponse = 0x00000001
	smb2FlagSigned   = 0x00000008

	smb2Dialect210 = 0x0210

	statusMoreProcessingRequired = 0xC0000016

	ntlmUnicode         uint32 = 0x00000001
	ntlmRequestTarget   uint32 = 0x00000004
	ntlmAlwaysSign      uint32 = 0x00008000
	ntlmNTLM            uint32 = 0x00000200
	ntlmTargetServer    uint32 = 0x00020000
	ntlmExtendedSession uint32 = 0x00080000
	ntlmTargetInfo      uint32 = 0x00800000
	ntlm128             uint32 = 0x20000000
	ntlmKeyExch         uint32 = 0x40000000
	ntlm56              uint32 = 0x80000000

	filetimeEpoch = 116444736000000000
)

func encodeUTF16(s string) []byte {
	u := utf16.Encode([]rune(s))
	b := make([]byte, 2*len(u))
	for i, v := range u {
		le.PutUint16(b[2*i:], v)
	}
	return b
}

func hmacMD5(key []byte, parts ...[]byte) []byte {
	h := hmac.New(md5.New, key)
	for _, p := range parts {
		h.Write(p)
	}
	return h.Sum(nil)
}

// probeClient is one SMB 2.1 connection.
type probeClient struct {
	conn       net.Conn
	messageID  uint64
	sessionID  uint64
	sessionKey []byte
}

func (c *probeClient) send(msg []byte) error {
	var h [4]byte
	if len(msg) > 0xffffff {
		return errors.New("message too large")
	}
	h[1], h[2], h[3] = byte(len(msg)>>16), byte(len(msg)>>8), byte(len(msg))
	if _, err := c.conn.Write(append(h[:], msg...)); err != nil {
		return err
	}
	return nil
}

func (c *probeClient) recv() ([]byte, error) {
	var h [4]byte
	if _, err := io.ReadFull(c.conn, h[:]); err != nil {
		return nil, err
	}
	if h[0] != 0 {
		return nil, fmt.Errorf("unexpected NetBIOS session frame type %d", h[0])
	}
	n := int(h[1])<<16 | int(h[2])<<8 | int(h[3])
	if n < smb2HeaderSize || n > 16<<20 {
		return nil, fmt.Errorf("implausible SMB2 frame length %d", n)
	}
	msg := make([]byte, n)
	if _, err := io.ReadFull(c.conn, msg); err != nil {
		return nil, err
	}
	if msg[0] != 0xFE || msg[1] != 'S' || msg[2] != 'M' || msg[3] != 'B' {
		return nil, errors.New("response is not SMB2")
	}
	return msg, nil
}

// roundTrip sends one SMB2 request and returns the raw response. When sign
// is true the request is signed with the session key and the response
// signature is verified.
func (c *probeClient) roundTrip(command uint16, flags uint32, treeID uint32, body []byte, sign bool) ([]byte, error) {
	msg := make([]byte, smb2HeaderSize+len(body))
	copy(msg, []byte{0xFE, 'S', 'M', 'B'})
	le.PutUint16(msg[4:], smb2HeaderSize)
	le.PutUint16(msg[14:], 1) // CreditRequest
	le.PutUint16(msg[12:], command)
	le.PutUint32(msg[16:], flags)
	le.PutUint64(msg[24:], c.messageID)
	c.messageID++
	le.PutUint32(msg[36:], treeID)
	le.PutUint64(msg[40:], c.sessionID)
	copy(msg[smb2HeaderSize:], body)
	if sign {
		le.PutUint32(msg[16:], flags|smb2FlagSigned)
		m := hmac.New(sha256.New, c.sessionKey)
		m.Write(msg)
		copy(msg[48:64], m.Sum(nil)[:16])
	}
	if err := c.send(msg); err != nil {
		return nil, err
	}
	resp, err := c.recv()
	if err != nil {
		return nil, err
	}
	if sign {
		if err := signIfPresent(c.sessionKey, resp); err != nil {
			return nil, err
		}
	}
	return resp, nil
}

// signIfPresent verifies a response signature when the server marked it
// signed. The expected signature is computed with the signature field zeroed,
// exactly as the server does.
func signIfPresent(key, resp []byte) error {
	if le.Uint32(resp[16:])&smb2FlagSigned == 0 {
		return nil
	}
	if len(key) == 0 {
		return errors.New("server signed a response before a session key existed")
	}
	got := append([]byte(nil), resp[48:64]...)
	copy(resp[48:64], make([]byte, 16))
	m := hmac.New(sha256.New, key)
	m.Write(resp)
	want := m.Sum(nil)[:16]
	copy(resp[48:64], got)
	if !hmac.Equal(got, want) {
		return errors.New("response signature does not verify")
	}
	return nil
}

func smbStatus(resp []byte) uint32 { return le.Uint32(resp[8:]) }

func (c *probeClient) negotiate() error {
	body := make([]byte, 36, 38)
	le.PutUint16(body[0:], 36) // StructureSize
	le.PutUint16(body[2:], 1)  // DialectCount
	le.PutUint16(body[4:], 1)  // SecurityMode: signing enabled
	var guid [16]byte
	_, _ = rand.Read(guid[:])
	copy(body[12:28], guid[:])
	body = append(body, 0x10, 0x02) // SMB 2.1
	resp, err := c.roundTrip(smb2CmdNegotiate, 0, 0, body, false)
	if err != nil {
		return fmt.Errorf("negotiate: %w", err)
	}
	if st := smbStatus(resp); st != 0 {
		return fmt.Errorf("negotiate: server returned status 0x%08X", st)
	}
	if len(resp) < smb2HeaderSize+64 {
		return errors.New("negotiate: short response")
	}
	dialect := le.Uint16(resp[smb2HeaderSize+4:])
	if dialect != smb2Dialect210 {
		return fmt.Errorf("negotiate: server chose dialect 0x%04X, expected SMB 2.1", dialect)
	}
	return nil
}

func buildNTLMType1() []byte {
	// Negotiate: Unicode, RequestTarget, NTLM, AlwaysSign, ExtendedSession-
	// Security, TargetInfo, 128-bit and 56-bit. No KEY_EXCH (so the session
	// key is the NTLMv2 session base key) and no VERSION (keeps the message
	// at the fixed 32 bytes).
	flags := ntlmUnicode | ntlmRequestTarget | ntlmNTLM | ntlmAlwaysSign |
		ntlmExtendedSession | ntlmTargetInfo | ntlm128 | ntlm56
	msg := make([]byte, 32)
	copy(msg, "NTLMSSP\x00")
	le.PutUint32(msg[8:], 1)
	le.PutUint32(msg[12:], flags)
	le.PutUint32(msg[16:], 0)  // domain length
	le.PutUint32(msg[20:], 32) // domain offset
	le.PutUint32(msg[24:], 0)  // workstation length
	le.PutUint32(msg[28:], 32) // workstation offset
	return msg
}

func putSecBuf(b []byte, n, off int) {
	le.PutUint16(b[0:], uint16(n))
	le.PutUint16(b[2:], uint16(n))
	le.PutUint32(b[4:], uint32(off))
}

// buildNTLMType3 answers an NTLMSSP Type 2 challenge with an NTLMv2
// AUTHENTICATE message for user/password. It returns the message and the
// exported session key (the NTLMv2 session base key, since KEY_EXCH was not
// requested).
func buildNTLMType3(type2 []byte, user, password, domain string) ([]byte, []byte, error) {
	if len(type2) < 48 || !bytes.HasPrefix(type2, []byte("NTLMSSP\x00")) || le.Uint32(type2[8:]) != 2 {
		return nil, nil, errors.New("session setup: server did not send an NTLMSSP challenge")
	}
	flags := le.Uint32(type2[20:])
	if flags&ntlmKeyExch != 0 {
		return nil, nil, errors.New("session setup: server requested key exchange, which this probe does not implement")
	}
	serverChallenge := type2[24:32]
	tiLen := int(le.Uint16(type2[40:]))
	tiOff := int(le.Uint32(type2[44:]))
	if tiOff < 0 || tiLen < 0 || tiOff+tiLen > len(type2) {
		return nil, nil, errors.New("session setup: malformed target info in NTLM challenge")
	}
	targetInfo := type2[tiOff : tiOff+tiLen]

	ntHash := smbserver.NTHash(password)
	owf := hmacMD5(ntHash[:], encodeUTF16(strings.ToUpper(user)+domain))

	// NTLMv2 client challenge: 8 random bytes, current FILETIME and the
	// server's target info, preceded by the fixed 28-byte header.
	blob := make([]byte, 0, 28+8+len(targetInfo)+4)
	blob = append(blob, 0x01, 0x01, 0x00, 0x00, 0, 0, 0, 0)
	var ts [8]byte
	le.PutUint64(ts[:], uint64(time.Now().UnixNano()/100)+filetimeEpoch)
	blob = append(blob, ts[:]...)
	var clientChallenge [8]byte
	_, _ = rand.Read(clientChallenge[:])
	blob = append(blob, clientChallenge[:]...)
	blob = append(blob, 0, 0, 0, 0)
	blob = append(blob, targetInfo...)
	blob = append(blob, 0, 0, 0, 0)

	proof := hmacMD5(owf, serverChallenge, blob)
	ntResp := append(append([]byte(nil), proof...), blob...)
	sessionKey := hmacMD5(owf, proof)

	domainB := encodeUTF16(domain)
	userB := encodeUTF16(user)
	const fixed = 64
	ntOff := fixed
	domOff := ntOff + len(ntResp)
	userOff := domOff + len(domainB)
	end := userOff + len(userB)

	msg := make([]byte, fixed, end)
	copy(msg, "NTLMSSP\x00")
	le.PutUint32(msg[8:], 3)
	putSecBuf(msg[20:], len(ntResp), ntOff)
	putSecBuf(msg[28:], len(domainB), domOff)
	putSecBuf(msg[36:], len(userB), userOff)
	putSecBuf(msg[44:], 0, end) // workstation: empty
	putSecBuf(msg[52:], 0, end) // encrypted random session key: none
	// The server reads Unicode and KEY_EXCH from these flags; keep the
	// rest consistent with the Type 1 message.
	le.PutUint32(msg[60:], ntlmUnicode|ntlmNTLM|ntlmAlwaysSign|ntlmExtendedSession|ntlm128|ntlm56)
	msg = append(msg, ntResp...)
	msg = append(msg, domainB...)
	msg = append(msg, userB...)
	return msg, sessionKey, nil
}

func (c *probeClient) sessionSetup(user, password, domain string) error {
	sendSetup := func(token []byte, sessionID uint64) ([]byte, error) {
		body := make([]byte, 24, 24+len(token))
		le.PutUint16(body[0:], 25) // StructureSize
		body[3] = 1                // SecurityMode: signing enabled
		le.PutUint16(body[12:], smb2HeaderSize+24)
		le.PutUint16(body[14:], uint16(len(token)))
		body = append(body, token...)
		c.sessionID = sessionID
		return c.roundTrip(smb2CmdSessionSetup, 0, 0, body, false)
	}

	type1 := buildNTLMType1()
	resp, err := sendSetup(type1, 0)
	if err != nil {
		return fmt.Errorf("session setup round 1: %w", err)
	}
	if st := smbStatus(resp); st != statusMoreProcessingRequired {
		return fmt.Errorf("session setup round 1: unexpected status 0x%08X", st)
	}
	sid := le.Uint64(resp[40:])
	if sid == 0 {
		return errors.New("session setup round 1: server assigned no session id")
	}
	if len(resp) < smb2HeaderSize+8 {
		return errors.New("session setup round 1: short response")
	}
	secOff := int(le.Uint16(resp[smb2HeaderSize+4:]))
	secLen := int(le.Uint16(resp[smb2HeaderSize+6:]))
	if secOff < smb2HeaderSize || secLen <= 0 || secOff+secLen > len(resp) {
		return errors.New("session setup round 1: malformed security buffer")
	}
	sec := resp[secOff : secOff+secLen]
	type2 := sec
	if !bytes.HasPrefix(type2, []byte("NTLMSSP\x00")) {
		// Tolerate a SPNEGO wrapper: the challenge is the only NTLMSSP
		// blob in the token.
		if i := bytes.Index(sec, []byte("NTLMSSP\x00")); i >= 0 {
			type2 = sec[i:]
		}
	}
	type3, key, err := buildNTLMType3(type2, user, password, domain)
	if err != nil {
		return err
	}
	resp, err = sendSetup(type3, sid)
	if err != nil {
		return fmt.Errorf("session setup round 2: %w", err)
	}
	if st := smbStatus(resp); st != 0 {
		if st == 0xC000006D {
			return errors.New("authentication rejected (STATUS_LOGON_FAILURE): wrong user or password, or anonymous/guest logon refused")
		}
		return fmt.Errorf("session setup round 2: server returned status 0x%08X", st)
	}
	if got := le.Uint64(resp[40:]); got != sid {
		return fmt.Errorf("session setup round 2: session id changed (0x%X -> 0x%X)", sid, got)
	}
	c.sessionID = sid
	c.sessionKey = key
	// The server signs the response that completes authentication with the
	// key just derived; verify it before relying on the session.
	if err := signIfPresent(key, resp); err != nil {
		return fmt.Errorf("session setup round 2: %w", err)
	}
	return nil
}

func (c *probeClient) treeConnect(host, share string) error {
	path := `\\` + host + `\` + share
	pathB := encodeUTF16(path)
	body := make([]byte, 8, 8+len(pathB))
	le.PutUint16(body[0:], 9) // StructureSize
	le.PutUint16(body[4:], smb2HeaderSize+8)
	le.PutUint16(body[6:], uint16(len(pathB)))
	body = append(body, pathB...)
	resp, err := c.roundTrip(smb2CmdTreeConnect, 0, 0, body, true)
	if err != nil {
		return fmt.Errorf("tree connect: %w", err)
	}
	if st := smbStatus(resp); st != 0 {
		if st == 0xC00000CC {
			return fmt.Errorf("tree connect rejected (STATUS_BAD_NETWORK_NAME): share %q is not served", share)
		}
		return fmt.Errorf("tree connect: server returned status 0x%08X", st)
	}
	if len(resp) < smb2HeaderSize+16 {
		return errors.New("tree connect: short response")
	}
	if shareType := resp[smb2HeaderSize+2]; shareType != 1 {
		return fmt.Errorf("tree connect: share type is %d, expected a disk share", shareType)
	}
	return nil
}

// probeEndpoint performs the readiness check against host:port.
func probeEndpoint(host string, port int, user, password, share string) error {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	d := net.Dialer{Timeout: 5 * time.Second}
	conn, err := d.Dial("tcp", addr)
	if err != nil {
		return fmt.Errorf("connect %s: %w", addr, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	c := &probeClient{conn: conn}
	if err := c.negotiate(); err != nil {
		return err
	}
	if err := c.sessionSetup(user, password, "WORKGROUP"); err != nil {
		return err
	}
	if err := c.treeConnect(host, share); err != nil {
		return err
	}
	return nil
}
