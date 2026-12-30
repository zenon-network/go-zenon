package legacy

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/codec/rlp"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
)

// Pre-EIP-8 RLPx framing & security constants (spec/08 §1.2, spec/02 §7 Issue #108).
const (
	eciesOverhead    = 65 + 16 + 32 // 0x04||R[64] + iv[16] + HMAC-SHA256[32] = 113 bytes
	authPlainLen     = 194          // sig[65] + keccak(ephemPub)[32] + staticPub[64] + nonce[32] + 0x00
	authWireLen      = authPlainLen + eciesOverhead
	authRespPlainLen = 97 // ephemPub[64] + nonce[32] + 0x00
	authRespWireLen  = authRespPlainLen + eciesOverhead

	// HandshakeFrameSize caps all frames until protoHandshake + checkPeer succeed (Issue #108).
	HandshakeFrameSize uint32 = 2057
	// MaxFrameSize caps post-handshake frames (10,485,760B payload + up to 9B RLP code).
	MaxFrameSize uint32 = 10485769
	// InitialPayloadBuffer is the starting size of the doubling read buffer (64 KiB).
	InitialPayloadBuffer = 64 * 1024

	RLPxReadTimeout  = 30 * time.Second
	RLPxWriteTimeout = 20 * time.Second
	RLPxPingInterval = 15 * time.Second

	// RLPxHandshakeTimeout is the single total budget for the encryption
	// handshake (authMsg/authResp) AND the base protocol handshake (0x00) in
	// both directions, matching go-zenon's handshakeTimeout (p2p/rlpx.go). The
	// per-frame RLPxReadTimeout/RLPxWriteTimeout only apply after
	// SetHandshakeComplete, so an idle or trickling peer cannot hold a pending
	// handshake slot for longer than this (LUP-177).
	RLPxHandshakeTimeout = 5 * time.Second
)

var (
	ErrECIESInvalidCiphertext = errors.New("rlpx: invalid ECIES ciphertext")
	ErrECIESBadMAC            = errors.New("rlpx: ECIES HMAC mismatch")
	ErrRLPxHandshakeFailed    = errors.New("rlpx: encrypted handshake failed")
	ErrRLPxBadHeaderMAC       = errors.New("rlpx: invalid frame header MAC")
	ErrRLPxBadFrameMAC        = errors.New("rlpx: invalid frame body MAC")
	ErrRLPxFrameTooLarge      = errors.New("rlpx: frame exceeds maximum allowed size")
)

var rlpHeaderZeroPad = [13]byte{0xc2, 0x80, 0x80}

func eciesDeriveKeys(sharedX [32]byte) (ke [16]byte, km [32]byte) {
	// NIST SP 800-56A Concat KDF (counter = 0x00000001 || sharedX) -> 32B
	var kdfIn [36]byte
	kdfIn[3] = 0x01
	copy(kdfIn[4:], sharedX[:])
	k := sha256.Sum256(kdfIn[:])
	copy(ke[:], k[0:16])
	km = sha256.Sum256(k[16:32])
	clear(kdfIn[:])
	clear(k[:])
	return ke, km
}

// EncryptECIES encrypts pt for recipient pub65 using RLPx ECIES_AES128_SHA256:
// 0x04 || R_pub[64] || iv[16] || AES128_CTR(Ke, iv, pt) || HMAC_SHA256(Km, iv || C).
func EncryptECIES(pub65 [65]byte, pt []byte) ([]byte, error) {
	ephem, err := p2p.GeneratePrivateKey()
	if err != nil {
		return nil, err
	}
	defer ephem.Zeroize()

	ephemScalar := ephem.Bytes()
	defer clear(ephemScalar[:])

	sharedX, err := crypto.ECDHX(ephemScalar, pub65[:])
	if err != nil {
		return nil, fmt.Errorf("rlpx ecies encrypt: %w", err)
	}
	defer clear(sharedX[:])

	ke, km := eciesDeriveKeys(sharedX)
	defer clear(ke[:])
	defer clear(km[:])

	block, err := aes.NewCipher(ke[:])
	if err != nil {
		return nil, err
	}

	out := make([]byte, eciesOverhead+len(pt))
	ephemPub := ephem.PublicKey65()
	copy(out[0:65], ephemPub[:])

	iv := out[65:81]
	if _, err := rand.Read(iv); err != nil {
		return nil, err
	}

	ciphertext := out[81 : 81+len(pt)]
	cipher.NewCTR(block, iv).XORKeyStream(ciphertext, pt)

	mac := hmac.New(sha256.New, km[:])
	_, _ = mac.Write(iv)
	_, _ = mac.Write(ciphertext)
	mac.Sum(out[81+len(pt) : 81+len(pt)])
	return out, nil
}

// DecryptECIES verifies the HMAC-SHA256 tag in constant time before decrypting
// an ECIES_AES128_SHA256 payload using priv.
func DecryptECIES(priv [32]byte, ct []byte) ([]byte, error) {
	if len(ct) < eciesOverhead || ct[0] != 0x04 {
		return nil, ErrECIESInvalidCiphertext
	}
	sharedX, err := crypto.ECDHX(priv, ct[0:65])
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrECIESInvalidCiphertext, err)
	}
	defer clear(sharedX[:])

	ke, km := eciesDeriveKeys(sharedX)
	defer clear(ke[:])
	defer clear(km[:])

	iv := ct[65:81]
	ciphertext := ct[81 : len(ct)-32]
	gotTag := ct[len(ct)-32:]

	mac := hmac.New(sha256.New, km[:])
	_, _ = mac.Write(iv)
	_, _ = mac.Write(ciphertext)
	var wantTag [32]byte
	mac.Sum(wantTag[:0])
	if subtle.ConstantTimeCompare(gotTag, wantTag[:]) != 1 {
		return nil, ErrECIESBadMAC
	}

	block, err := aes.NewCipher(ke[:])
	if err != nil {
		return nil, err
	}
	pt := make([]byte, len(ciphertext))
	cipher.NewCTR(block, iv).XORKeyStream(pt, ciphertext)
	return pt, nil
}

func xor32(a, b [32]byte) [32]byte {
	var out [32]byte
	for i := 0; i < 32; i++ {
		out[i] = a[i] ^ b[i]
	}
	return out
}

// RLPxConn wraps a net.Conn with Pre-EIP-8 RLPx hybrid AES-256-CTR encryption and
// running FIPS-202 SHA3-256 frame MAC authentication (spec/08 §1.2).
type RLPxConn struct {
	conn     net.Conn
	remoteID p2p.NodeID

	readMu    sync.Mutex
	dec       cipher.Stream
	macDecBlk cipher.Block
	inMAC     crypto.KeccakSponge

	writeMu   sync.Mutex
	enc       cipher.Stream
	macEncBlk cipher.Block
	outMAC    crypto.KeccakSponge

	maxFrameSize atomic.Uint32
	// handshakeDeadline (zero = none) caps every frame read/write deadline
	// until SetHandshakeComplete, so the base protocol handshake shares the
	// encryption handshake's total budget instead of getting a fresh 30s/20s
	// per frame. It is set once at construction and never mutated, so it keeps
	// the monotonic clock reading of the time.Now() it was derived from; the
	// cap is lifted by handshakeDone instead.
	handshakeDeadline time.Time
	handshakeDone     atomic.Bool
}

// RemoteID returns the authenticated 64-byte secp256k1 NodeID of the peer.
func (c *RLPxConn) RemoteID() p2p.NodeID {
	return c.remoteID
}

// SetHandshakeComplete raises the frame size cap from HandshakeFrameSize (2,057B)
// to MaxFrameSize (10,485,769B) and lifts the total handshake deadline so the
// normal per-frame read/write timeouts apply. MUST be called only after
// protoHandshake + checkPeer succeed.
func (c *RLPxConn) SetHandshakeComplete() {
	c.handshakeDone.Store(true)
	c.maxFrameSize.Store(MaxFrameSize)
}

// frameDeadline returns now+timeout, capped at the total handshake deadline
// while the handshake is still in progress.
func (c *RLPxConn) frameDeadline(timeout time.Duration) time.Time {
	d := time.Now().Add(timeout)
	if !c.handshakeDone.Load() && !c.handshakeDeadline.IsZero() && c.handshakeDeadline.Before(d) {
		return c.handshakeDeadline
	}
	return d
}

// MaxFrameLimit returns the currently active maximum frame size limit.
func (c *RLPxConn) MaxFrameLimit() uint32 {
	return c.maxFrameSize.Load()
}

// Close closes the underlying network connection.
func (c *RLPxConn) Close() error {
	return c.conn.Close()
}

func newRLPxConnFromSecrets(
	conn net.Conn,
	remoteID p2p.NodeID,
	initiator bool,
	ecdhe [32]byte,
	initNonce [32]byte,
	respNonce [32]byte,
	encAuthMsg []byte,
	encAuthResp []byte,
	handshakeDeadline time.Time,
) (*RLPxConn, error) {
	// Hybrid KDF: Legacy Keccak-256 for secrets (spec/08 §1.2).
	nonceHash := crypto.Keccak256(respNonce[:], initNonce[:])
	shared := crypto.Keccak256(ecdhe[:], nonceHash[:])
	aesSecret := crypto.Keccak256(ecdhe[:], shared[:])
	macSecret := crypto.Keccak256(ecdhe[:], aesSecret[:])
	defer clear(nonceHash[:])
	defer clear(shared[:])
	defer clear(aesSecret[:])
	defer clear(macSecret[:])

	aesBlk, err := aes.NewCipher(aesSecret[:])
	if err != nil {
		return nil, err
	}
	macEncBlk, err := aes.NewCipher(macSecret[:])
	if err != nil {
		return nil, err
	}
	macDecBlk, err := aes.NewCipher(macSecret[:])
	if err != nil {
		return nil, err
	}

	// Running egressMAC / ingressMAC: FIPS-202 SHA3-256 (domain 0x06, spec/08 §1.2).
	mac1 := crypto.NewSHA3256()
	seed1 := xor32(macSecret, respNonce)
	_, _ = mac1.Write(seed1[:])
	_, _ = mac1.Write(encAuthMsg)

	mac2 := crypto.NewSHA3256()
	seed2 := xor32(macSecret, initNonce)
	_, _ = mac2.Write(seed2[:])
	_, _ = mac2.Write(encAuthResp)

	var zeroIV [aes.BlockSize]byte
	rc := &RLPxConn{
		conn:      conn,
		remoteID:  remoteID,
		enc:       cipher.NewCTR(aesBlk, zeroIV[:]),
		dec:       cipher.NewCTR(aesBlk, zeroIV[:]),
		macEncBlk: macEncBlk,
		macDecBlk: macDecBlk,
		// The remaining pre-SetHandshakeComplete frame I/O (base protocol
		// handshake, rejection discMsgs) shares the encryption handshake's
		// deadline. A zero deadline leaves frame I/O uncapped.
		handshakeDeadline: handshakeDeadline,
	}
	if initiator {
		rc.outMAC = mac1
		rc.inMAC = mac2
	} else {
		rc.outMAC = mac2
		rc.inMAC = mac1
	}
	// Pre-handshake frame cap (Issue #108)
	rc.maxFrameSize.Store(HandshakeFrameSize)
	return rc, nil
}

// DoEncHandshakeClient performs the Pre-EIP-8 RLPx initiator handshake over conn.
// The encryption handshake and every frame exchanged before SetHandshakeComplete
// share one RLPxHandshakeTimeout budget.
func DoEncHandshakeClient(conn net.Conn, localKey *p2p.PrivateKey, remoteID p2p.NodeID) (*RLPxConn, error) {
	return doEncHandshakeClient(conn, localKey, remoteID, time.Now().Add(RLPxHandshakeTimeout))
}

func doEncHandshakeClient(conn net.Conn, localKey *p2p.PrivateKey, remoteID p2p.NodeID, deadline time.Time) (*RLPxConn, error) {
	if localKey == nil {
		return nil, p2p.ErrInvalidPrivateKey
	}
	if err := crypto.ValidateNodeID64(remoteID[:]); err != nil {
		return nil, fmt.Errorf("%w: invalid remote ID: %v", ErrRLPxHandshakeFailed, err)
	}

	var initNonce [32]byte
	if _, err := rand.Read(initNonce[:]); err != nil {
		return nil, err
	}
	initRand, err := p2p.GeneratePrivateKey()
	if err != nil {
		return nil, err
	}
	defer initRand.Zeroize()

	localScalar := localKey.Bytes()
	defer clear(localScalar[:])
	initRandScalar := initRand.Bytes()
	defer clear(initRandScalar[:])

	remotePub65 := remoteID.Uncompressed65()
	staticShared, err := crypto.ECDHX(localScalar, remotePub65[:])
	if err != nil {
		return nil, fmt.Errorf("%w: static ECDH: %v", ErrRLPxHandshakeFailed, err)
	}
	defer clear(staticShared[:])

	signed := xor32(staticShared, initNonce)
	sig, err := crypto.SignRecoverable(signed[:], initRandScalar[:])
	if err != nil {
		return nil, fmt.Errorf("%w: signing auth: %v", ErrRLPxHandshakeFailed, err)
	}

	initRandID := initRand.NodeID()
	initRandHash := crypto.Keccak256(initRandID[:])
	localID := localKey.NodeID()

	var authPlain [authPlainLen]byte
	copy(authPlain[0:65], sig[:])
	copy(authPlain[65:97], initRandHash[:])
	copy(authPlain[97:161], localID[:])
	copy(authPlain[161:193], initNonce[:])
	authPlain[193] = 0x00

	encAuthMsg, err := EncryptECIES(remotePub65, authPlain[:])
	if err != nil {
		return nil, fmt.Errorf("%w: encrypting auth: %v", ErrRLPxHandshakeFailed, err)
	}
	if len(encAuthMsg) != authWireLen {
		return nil, fmt.Errorf("%w: unexpected auth wire length %d", ErrRLPxHandshakeFailed, len(encAuthMsg))
	}

	_ = conn.SetDeadline(deadline)
	defer func() { _ = conn.SetDeadline(time.Time{}) }()

	if _, err := conn.Write(encAuthMsg); err != nil {
		return nil, err
	}

	var encAuthResp [authRespWireLen]byte
	if _, err := io.ReadFull(conn, encAuthResp[:]); err != nil {
		return nil, err
	}
	respPlain, err := DecryptECIES(localScalar, encAuthResp[:])
	if err != nil {
		return nil, fmt.Errorf("%w: decrypting authResp: %v", ErrRLPxHandshakeFailed, err)
	}
	if len(respPlain) != authRespPlainLen {
		return nil, fmt.Errorf("%w: invalid authResp plaintext len %d", ErrRLPxHandshakeFailed, len(respPlain))
	}
	respRandID, err := p2p.NodeIDFromBytes(respPlain[0:64])
	if err != nil {
		return nil, fmt.Errorf("%w: invalid responder ephemeral key: %v", ErrRLPxHandshakeFailed, err)
	}
	var respNonce [32]byte
	copy(respNonce[:], respPlain[64:96])

	respRandPub65 := respRandID.Uncompressed65()
	ecdhe, err := crypto.ECDHX(initRandScalar, respRandPub65[:])
	if err != nil {
		return nil, fmt.Errorf("%w: ephemeral ECDH: %v", ErrRLPxHandshakeFailed, err)
	}
	defer clear(ecdhe[:])

	return newRLPxConnFromSecrets(conn, remoteID, true, ecdhe, initNonce, respNonce, encAuthMsg, encAuthResp[:], deadline)
}

// DoEncHandshakeServer performs the Pre-EIP-8 RLPx responder handshake over conn.
// The encryption handshake and every frame exchanged before SetHandshakeComplete
// share one RLPxHandshakeTimeout budget.
func DoEncHandshakeServer(conn net.Conn, localKey *p2p.PrivateKey) (*RLPxConn, error) {
	return doEncHandshakeServer(conn, localKey, time.Now().Add(RLPxHandshakeTimeout))
}

func doEncHandshakeServer(conn net.Conn, localKey *p2p.PrivateKey, deadline time.Time) (*RLPxConn, error) {
	if localKey == nil {
		return nil, p2p.ErrInvalidPrivateKey
	}
	localScalar := localKey.Bytes()
	defer clear(localScalar[:])

	_ = conn.SetDeadline(deadline)
	defer func() { _ = conn.SetDeadline(time.Time{}) }()

	var encAuthMsg [authWireLen]byte
	if _, err := io.ReadFull(conn, encAuthMsg[:]); err != nil {
		return nil, err
	}
	authPlain, err := DecryptECIES(localScalar, encAuthMsg[:])
	if err != nil {
		return nil, fmt.Errorf("%w: decrypting authMsg: %v", ErrRLPxHandshakeFailed, err)
	}
	if len(authPlain) != authPlainLen {
		return nil, fmt.Errorf("%w: invalid authMsg plaintext len %d", ErrRLPxHandshakeFailed, len(authPlain))
	}

	sig := authPlain[0:65]
	initRandPubHash := authPlain[65:97]
	remoteID, err := p2p.NodeIDFromBytes(authPlain[97:161])
	if err != nil {
		return nil, fmt.Errorf("%w: invalid initiator static key: %v", ErrRLPxHandshakeFailed, err)
	}
	var initNonce [32]byte
	copy(initNonce[:], authPlain[161:193])

	remotePub65 := remoteID.Uncompressed65()
	staticShared, err := crypto.ECDHX(localScalar, remotePub65[:])
	if err != nil {
		return nil, fmt.Errorf("%w: static ECDH: %v", ErrRLPxHandshakeFailed, err)
	}
	defer clear(staticShared[:])

	signed := xor32(staticShared, initNonce)
	initRandPub65, err := crypto.RecoverPubkey(signed[:], sig)
	if err != nil {
		return nil, fmt.Errorf("%w: recovering initiator ephemeral key: %v", ErrRLPxHandshakeFailed, err)
	}
	gotHash := crypto.Keccak256(initRandPub65[1:65])
	if subtle.ConstantTimeCompare(gotHash[:], initRandPubHash) != 1 {
		return nil, fmt.Errorf("%w: initiator ephemeral pubkey hash mismatch", ErrRLPxHandshakeFailed)
	}

	var respNonce [32]byte
	if _, err := rand.Read(respNonce[:]); err != nil {
		return nil, err
	}
	respRand, err := p2p.GeneratePrivateKey()
	if err != nil {
		return nil, err
	}
	defer respRand.Zeroize()

	respRandID := respRand.NodeID()
	var respPlain [authRespPlainLen]byte
	copy(respPlain[0:64], respRandID[:])
	copy(respPlain[64:96], respNonce[:])
	respPlain[96] = 0x00

	encAuthResp, err := EncryptECIES(remotePub65, respPlain[:])
	if err != nil {
		return nil, fmt.Errorf("%w: encrypting authResp: %v", ErrRLPxHandshakeFailed, err)
	}
	if len(encAuthResp) != authRespWireLen {
		return nil, fmt.Errorf("%w: unexpected authResp wire length %d", ErrRLPxHandshakeFailed, len(encAuthResp))
	}
	if _, err := conn.Write(encAuthResp); err != nil {
		return nil, err
	}

	respRandScalar := respRand.Bytes()
	defer clear(respRandScalar[:])
	ecdhe, err := crypto.ECDHX(respRandScalar, initRandPub65[:])
	if err != nil {
		return nil, fmt.Errorf("%w: ephemeral ECDH: %v", ErrRLPxHandshakeFailed, err)
	}
	defer clear(ecdhe[:])

	return newRLPxConnFromSecrets(conn, remoteID, false, ecdhe, initNonce, respNonce, encAuthMsg[:], encAuthResp, deadline)
}

func updateMAC(mac *crypto.KeccakSponge, macBlk cipher.Block, seed []byte) [16]byte {
	sum := mac.CloneSum()
	var aesBuf [16]byte
	macBlk.Encrypt(aesBuf[:], sum[0:16])
	for i := 0; i < 16; i++ {
		aesBuf[i] ^= seed[i]
	}
	_, _ = mac.Write(aesBuf[:])
	outSum := mac.CloneSum()
	var tag [16]byte
	copy(tag[:], outSum[0:16])
	return tag
}

// WriteMsg frames, encrypts, and authenticates msg using RLPx AES-256-CTR + FIPS-202 SHA3-256 MAC.
func (c *RLPxConn) WriteMsg(msg p2p.Msg) error {
	return c.writeMsgWithTimeout(msg, RLPxWriteTimeout)
}

// WriteDisc sends a best-effort discMsg (0x01) with a bounded short write timeout
// for handshake rejection paths so pending slots never stall behind slow peers.
func (c *RLPxConn) WriteDisc(reason p2p.DiscReason, timeout time.Duration) error {
	return c.writeMsgWithTimeout(p2p.Msg{
		Code:    p2p.DiscMsgCode,
		Payload: p2p.EncodeDiscReason(reason),
	}, timeout)
}

// TryWriteDisc attempts to send a best-effort discMsg (0x01) with a bounded short
// timeout only if writeMu is immediately available. If another goroutine (e.g. a
// writeLoop blocked on a stalled TCP socket) already holds writeMu, TryWriteDisc
// returns immediately so Disconnect/Stop never stalls behind a 20s write deadline.
func (c *RLPxConn) TryWriteDisc(reason p2p.DiscReason, timeout time.Duration) bool {
	if !c.writeMu.TryLock() {
		return false
	}
	defer c.writeMu.Unlock()
	_ = c.writeMsgLocked(p2p.Msg{
		Code:    p2p.DiscMsgCode,
		Payload: p2p.EncodeDiscReason(reason),
	}, timeout)
	return true
}

func (c *RLPxConn) writeMsgWithTimeout(msg p2p.Msg, timeout time.Duration) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.writeMsgLocked(msg, timeout)
}

func (c *RLPxConn) writeMsgLocked(msg p2p.Msg, timeout time.Duration) error {
	codeRLP := rlp.AppendUint64(nil, msg.Code)
	fsize := uint64(len(codeRLP)) + uint64(len(msg.Payload))
	maxLimit := uint64(c.maxFrameSize.Load())
	if fsize > maxLimit {
		return fmt.Errorf("%w: %d > %d", ErrRLPxFrameTooLarge, fsize, maxLimit)
	}
	rsize := (fsize + 15) &^ 15

	var hdr [16]byte
	hdr[0] = byte(fsize >> 16)
	hdr[1] = byte(fsize >> 8)
	hdr[2] = byte(fsize)
	copy(hdr[3:], rlpHeaderZeroPad[:])

	var encHdr [16]byte
	c.enc.XORKeyStream(encHdr[:], hdr[:])
	hdrMAC := updateMAC(&c.outMAC, c.macEncBlk, encHdr[:])

	body := make([]byte, rsize)
	copy(body, codeRLP)
	copy(body[len(codeRLP):], msg.Payload)
	c.enc.XORKeyStream(body, body)

	_, _ = c.outMAC.Write(body)
	fseed := c.outMAC.CloneSum()
	frameMAC := updateMAC(&c.outMAC, c.macEncBlk, fseed[0:16])

	_ = c.conn.SetWriteDeadline(c.frameDeadline(timeout))
	var wireHeader [32]byte
	copy(wireHeader[0:16], encHdr[:])
	copy(wireHeader[16:32], hdrMAC[:])
	// Coalesce wireHeader + body + frameMAC into a single writev/write syscall.
	bufs := net.Buffers{wireHeader[:], body, frameMAC[:]}
	_, err := bufs.WriteTo(c.conn)
	return err
}

// readFullDoubling reads exact length n from r starting with at most InitialPayloadBuffer (64 KiB)
// and doubling up to n, preventing upfront multi-megabyte allocation against truncated frames.
func readFullDoubling(r io.Reader, n int) ([]byte, error) {
	if n == 0 {
		return nil, nil
	}
	if n <= InitialPayloadBuffer {
		buf := make([]byte, n)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		return buf, nil
	}
	buf := make([]byte, 0, InitialPayloadBuffer)
	var chunk [InitialPayloadBuffer]byte
	for len(buf) < n {
		want := n - len(buf)
		if want > len(chunk) {
			want = len(chunk)
		}
		got, err := r.Read(chunk[:want])
		if got > 0 {
			if cap(buf) < len(buf)+got {
				nextCap := cap(buf) * 2
				if nextCap < len(buf)+got {
					nextCap = len(buf) + got
				}
				if nextCap > n {
					nextCap = n
				}
				grown := make([]byte, len(buf), nextCap)
				copy(grown, buf)
				buf = grown
			}
			buf = append(buf, chunk[:got]...)
		}
		if err != nil {
			if errors.Is(err, io.EOF) && len(buf) == n {
				break
			}
			return nil, err
		}
	}
	return buf, nil
}

// ReadMsg reads and authenticates one RLPx frame.
// Security invariant (Issue #108): verifies headerMAC BEFORE decrypting header length,
// enforces current frame size cap BEFORE allocating body, and verifies frameMAC BEFORE decrypting body.
func (c *RLPxConn) ReadMsg() (p2p.Msg, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()

	_ = c.conn.SetReadDeadline(c.frameDeadline(RLPxReadTimeout))

	var wireHdr [32]byte
	if _, err := io.ReadFull(c.conn, wireHdr[:]); err != nil {
		return p2p.Msg{}, err
	}
	encHdr := wireHdr[0:16]
	recvHdrMAC := wireHdr[16:32]

	// Mandatory: verify header MAC BEFORE decrypting frame size.
	wantHdrMAC := updateMAC(&c.inMAC, c.macDecBlk, encHdr)
	if subtle.ConstantTimeCompare(recvHdrMAC, wantHdrMAC[:]) != 1 {
		return p2p.Msg{}, ErrRLPxBadHeaderMAC
	}

	var hdr [16]byte
	c.dec.XORKeyStream(hdr[:], encHdr)
	fsize := uint32(hdr[0])<<16 | uint32(hdr[1])<<8 | uint32(hdr[2])

	maxLimit := c.maxFrameSize.Load()
	if fsize > maxLimit {
		return p2p.Msg{}, fmt.Errorf("%w: %d > %d", ErrRLPxFrameTooLarge, fsize, maxLimit)
	}
	rsize := int((uint64(fsize) + 15) &^ 15)

	encBody, err := readFullDoubling(c.conn, rsize)
	if err != nil {
		return p2p.Msg{}, err
	}
	var recvFrameMAC [16]byte
	if _, err := io.ReadFull(c.conn, recvFrameMAC[:]); err != nil {
		return p2p.Msg{}, err
	}

	// Verify frame MAC BEFORE decrypting payload.
	_, _ = c.inMAC.Write(encBody)
	fseed := c.inMAC.CloneSum()
	wantFrameMAC := updateMAC(&c.inMAC, c.macDecBlk, fseed[0:16])
	if subtle.ConstantTimeCompare(recvFrameMAC[:], wantFrameMAC[:]) != 1 {
		return p2p.Msg{}, ErrRLPxBadFrameMAC
	}

	if len(encBody) > 0 {
		c.dec.XORKeyStream(encBody, encBody)
	}
	plain := encBody[:fsize]
	code, payload, err := rlp.DecodeUint64(plain)
	if err != nil {
		return p2p.Msg{}, fmt.Errorf("rlpx: decoding msg code: %w", err)
	}
	if uint64(len(payload)) > uint64(p2p.MaxMsgSize) {
		return p2p.Msg{}, p2p.ErrMsgTooLarge
	}
	// encBody is uniquely owned by this frame; slice payload directly without double-copying.
	return p2p.Msg{
		Code:       code,
		Size:       uint32(len(payload)),
		Payload:    payload[:len(payload):len(payload)],
		ReceivedAt: time.Now().UTC(),
	}, nil
}
