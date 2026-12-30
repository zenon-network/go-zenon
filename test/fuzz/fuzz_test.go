// Package fuzz_test provides Go native Fuzz* targets covering all 9 untrusted
// Zenon input surfaces listed in spec/10 §4 Phase 7:
//  1. RLP (core RLP + AccountBlock/Momentum/DetailedMomentum)
//  2. Protobuf (AccountBlock/Momentum/AccountHeader/HashHeight/Election/ConsensusPoint)
//  3. JSON AccountBlock & Momentum (jsonx depth/amount guards + rpc.ParseIncomingAccountBlockJSON)
//  4. Zenon ABI (ParseJSON + UnpackMethod/UnpackVariable + Issue #269 dynamic slice aliasing)
//  5. enode:// & NodeID parsing (PR #353 secp256k1 validation)
//  6. Discovery v4 UDP packet decode
//  7. RLPx ECIES, handshake & frame decode
//  8. secp256k1 / BIP-340 / Ed25519 / Bech32 cryptographic verification
//  9. verifier.VerifyAccountBlock & verifier.VerifyMomentumStatic
package fuzz_test

import (
	"bytes"
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/zenon-network/go-zenon-v1/internal/chain"
	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/codec/jsonx"
	"github.com/zenon-network/go-zenon-v1/internal/codec/rlp"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/election"
	"github.com/zenon-network/go-zenon-v1/internal/consensus/points"
	"github.com/zenon-network/go-zenon-v1/internal/crypto"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/p2p/legacy"
	"github.com/zenon-network/go-zenon-v1/internal/rpc"
	"github.com/zenon-network/go-zenon-v1/internal/storage"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/plasma"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/spork"
	"github.com/zenon-network/go-zenon-v1/internal/vm/verifier"
)

// -----------------------------------------------------------------------------
// Helpers for deterministic valid seed corpora
// -----------------------------------------------------------------------------

func seedAccountBlock() *nom.AccountBlock {
	var seed [32]byte
	seed[0] = 0x42
	pub, priv, _ := crypto.Ed25519KeyPairFromSeed(seed[:])
	b := &nom.AccountBlock{
		Version:              1,
		ChainIdentifier:      1,
		BlockType:            nom.BlockTypeUserSend,
		Height:               1,
		MomentumAcknowledged: types.HashHeight{Hash: types.Hash{0x01}, Height: 1},
		Address:              types.PubKeyToAddress(pub),
		ToAddress:            types.PlasmaContract,
		TokenStandard:        types.ZnnTokenStandard,
		Amount:               common.FromUint64(100_000_000),
		FusedPlasma:          21_000,
		BasePlasma:           21_000,
		TotalPlasma:          21_000,
		Data:                 []byte{0x01, 0x02, 0x03, 0x04},
		PublicKey:            pub,
	}
	b.Hash = b.ComputeHash()
	sig, _ := crypto.SignEd25519(priv, b.Hash[:])
	b.Signature = sig[:]
	return b
}

func seedMomentum() *nom.Momentum {
	var seed [32]byte
	seed[0] = 0x77
	pub, priv, _ := crypto.Ed25519KeyPairFromSeed(seed[:])
	b := seedAccountBlock()
	m := &nom.Momentum{
		Version:         2,
		ChainIdentifier: 1,
		PreviousHash:    types.Hash{0xaa},
		Height:          2,
		TimestampUnix:   1_700_000_010,
		Content:         nom.NewMomentumContent([]*nom.AccountBlock{b}),
		ChangesHash:     types.Hash{0xbb},
		PublicKey:       pub,
		NextFusionPrice: 1_000,
		NextWorkPrice:   1_000,
	}
	m.Hash = m.ComputeHash()
	sig, _ := crypto.SignEd25519(priv, m.Hash[:])
	m.Signature = sig[:]
	return m
}

// rlpWithDescendantPayload returns ab's RLP encoding with the payload of its
// DescendantBlocks list (element 12) replaced by payload, verbatim.
func rlpWithDescendantPayload(tb testing.TB, ab *nom.AccountBlock, payload []byte) []byte {
	tb.Helper()
	enc, err := ab.EncodeRLP()
	if err != nil {
		tb.Fatalf("EncodeRLP: %v", err)
	}
	inner, _, err := rlp.SplitList(enc)
	if err != nil {
		tb.Fatalf("SplitList: %v", err)
	}
	rem := inner
	for i := 0; i < 12; i++ {
		if _, _, rem, err = rlp.Split(rem); err != nil {
			tb.Fatalf("Split field %d: %v", i, err)
		}
	}
	head := inner[:len(inner)-len(rem)]
	_, _, tail, err := rlp.Split(rem)
	if err != nil {
		tb.Fatalf("Split descendant list: %v", err)
	}
	body := append([]byte(nil), head...)
	body = rlp.AppendList(body, payload)
	body = append(body, tail...)
	return rlp.AppendList(nil, body)
}

// -----------------------------------------------------------------------------
// 1. RLP Decode Fuzz Target
// -----------------------------------------------------------------------------

func FuzzRLPDecode(f *testing.F) {
	// A seed that fails to encode would silently shrink the corpus, so it
	// fails the target instead.
	mustEncode := func(name string, encode func() ([]byte, error)) []byte {
		f.Helper()
		raw, err := encode()
		if err != nil {
			f.Fatalf("encode %s seed: %v", name, err)
		}
		return raw
	}

	b := seedAccountBlock()
	blockRaw := mustEncode("account block", b.EncodeRLP)
	f.Add(blockRaw)
	m := seedMomentum()
	f.Add(mustEncode("momentum", m.EncodeRLP))
	dm := &nom.DetailedMomentum{Momentum: m, AccountBlocks: []*nom.AccountBlock{b}}
	f.Add(mustEncode("detailed momentum", dm.EncodeRLP))
	f.Add([]byte{})
	f.Add([]byte{0xc0})
	f.Add([]byte{0x80})
	f.Add([]byte{0xf8, 0xff, 0xff})
	f.Add(bytes.Repeat([]byte{0xc1}, 128))

	// #32 / LUP-166: nested DescendantBlocks, and descendant lists whose
	// children are empty lists (valid siblings first, then 0xc0 bytes).
	nested := seedAccountBlock()
	nested.DescendantBlocks = []*nom.AccountBlock{seedAccountBlock(), seedAccountBlock()}
	nested.DescendantBlocks[0].DescendantBlocks = []*nom.AccountBlock{seedAccountBlock()}
	f.Add(mustEncode("nested account block", nested.EncodeRLP))
	f.Add(rlpWithDescendantPayload(f, b, bytes.Repeat([]byte{0xc0}, 64)))
	f.Add(rlpWithDescendantPayload(f, b, append(append([]byte(nil), blockRaw...), 0xc0, 0xc0, 0xc0)))

	f.Fuzz(func(t *testing.T, data []byte) {
		_, _, _, _ = rlp.Split(data)
		_, _, _ = rlp.SplitList(data)
		_, _, _ = rlp.SplitString(data)
		_, _, _ = rlp.DecodeUint64(data)

		// The standalone decoder accepts only canonical RLP with no trailing
		// bytes, so every block it accepts, descendants included, must
		// re-encode to exactly the input.
		if ab, err := nom.DecodeAccountBlockRLP(data); err == nil {
			if ab == nil {
				t.Fatal("DecodeAccountBlockRLP returned a nil block without an error")
			}
			enc, err := ab.EncodeRLP()
			if err != nil {
				t.Fatalf("EncodeRLP of an accepted block: %v\ninput %x", err, data)
			}
			if !bytes.Equal(enc, data) {
				t.Fatalf("accepted block does not re-encode to its input:\ninput %x\n got  %x", data, enc)
			}
		}
		if mom, err := nom.DecodeMomentumRLP(data); err == nil && mom != nil {
			_, _ = mom.EncodeRLP()
		}
		if det, err := nom.DecodeDetailedMomentumRLP(data); err == nil && det != nil {
			_, _ = det.EncodeRLP()
		}
	})
}

// -----------------------------------------------------------------------------
// 2. Protobuf Decode Fuzz Target
// -----------------------------------------------------------------------------

func FuzzProtobufDecode(f *testing.F) {
	b := seedAccountBlock()
	if raw, err := b.SerializeProto(); err == nil {
		f.Add(raw)
	}
	m := seedMomentum()
	if raw, err := m.SerializeProto(); err == nil {
		f.Add(raw)
	}
	f.Add(nom.SerializeAccountHeaderProto(b.Header()))
	f.Add(nom.SerializeHashHeightProto(b.Identifier()))
	f.Add(election.EncodeElectionDataProto(&election.ElectionData{
		Producers: []types.Address{b.Address},
	}))
	f.Add([]byte{})
	f.Add([]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff})

	f.Fuzz(func(t *testing.T, data []byte) {
		if ab, err := nom.DeserializeAccountBlockProto(data); err == nil && ab != nil {
			_, _ = ab.SerializeProto()
		}
		if mom, err := nom.DeserializeMomentumProto(data); err == nil && mom != nil {
			_, _ = mom.SerializeProto()
		}
		_, _ = nom.DecodeAccountHeaderProto(data)
		_, _ = nom.DecodeHashHeightProto(data)
		_, _ = election.DecodeElectionDataProto(data)
		_, _ = points.DecodeConsensusPointProto(data)
	})
}

// -----------------------------------------------------------------------------
// 3. JSON AccountBlock & Momentum Fuzz Target
// -----------------------------------------------------------------------------

func FuzzJSONAccountBlock(f *testing.F) {
	b := seedAccountBlock()
	if raw, err := json.Marshal(b); err == nil {
		f.Add(raw)
	}
	m := seedMomentum()
	if raw, err := json.Marshal(m); err == nil {
		f.Add(raw)
	}
	f.Add([]byte(`{}`))
	f.Add([]byte(`null`))
	f.Add([]byte(`{"amount":"99999999999999999999999999999999999999999999999999999999999999999999999999999999"}`))
	f.Add(bytes.Repeat([]byte("["), 200))

	f.Fuzz(func(t *testing.T, data []byte) {
		_ = jsonx.CheckDepth(data, 64)
		_ = jsonx.CheckAmountDigits(string(data))

		var ab nom.AccountBlock
		if err := json.Unmarshal(data, &ab); err == nil {
			_, _ = json.Marshal(&ab)
		}
		var mom nom.Momentum
		if err := json.Unmarshal(data, &mom); err == nil {
			_, _ = json.Marshal(&mom)
		}
		if parsed, err := rpc.ParseIncomingAccountBlockJSON(json.RawMessage(data)); err == nil && parsed != nil {
			_ = parsed.ComputeHash()
		}
	})
}

// -----------------------------------------------------------------------------
// 4. Zenon ABI Decode & Issue #269 Aliasing Fuzz Target
// -----------------------------------------------------------------------------

func FuzzZenonABI(f *testing.F) {
	const dynSchema = `[
		{"type":"function","name":"TestDyn","inputs":[
			{"name":"strs","type":"string[]"},
			{"name":"blobs","type":"bytes[]"},
			{"name":"addrs","type":"address[]"}
		]}
	]`
	dynABI, err := abi.ParseJSON([]byte(dynSchema))
	if err != nil {
		f.Fatalf("ParseJSON dynSchema: %v", err)
	}
	plasmaABI := plasma.ABI()
	commonABI := abi_common.CommonABI()
	sporkABI := spork.ABI()

	if packed, err := plasmaABI.PackMethod("Fuse", types.PlasmaContract); err == nil {
		f.Add(packed)
	}
	if packed, err := sporkABI.PackMethod("ActivateSpork", types.DynamicPlasmaSpork); err == nil {
		f.Add(packed)
	}
	if packed, err := dynABI.PackMethod("TestDyn", []string{"a", "bb"}, [][]byte{{1, 2}}, []types.Address{types.PlasmaContract}); err == nil {
		f.Add(packed)
	}
	f.Add(abi_common.PackUpdate())
	f.Add([]byte{})
	f.Add(bytes.Repeat([]byte{0x00}, 256))
	f.Add(bytes.Repeat([]byte{0xff}, 128))

	f.Fuzz(func(t *testing.T, data []byte) {
		// Fuzz schema JSON parser on arbitrary input.
		_, _ = abi.ParseJSON(data)

		// Fuzz method unpacking & trailing-bytes checks.
		var addr types.Address
		_ = plasmaABI.UnpackMethod(&addr, "Fuse", data)
		if m, ok := plasmaABI.Methods["Fuse"]; ok {
			_, _ = abi.HasTrailingBytes(&m, data)
		}

		var sporkID types.Hash
		_ = sporkABI.UnpackMethod(&sporkID, "ActivateSpork", data)

		var mint struct {
			Zts    types.ZenonTokenStandard
			Amount common.Uint256
			Recv   types.Address
		}
		_ = commonABI.UnpackMethod(&mint, "Mint", data)

		// Fuzz dynamic-slice unpacking (guards Issue #269 aliased memory bombs).
		var dynOut struct {
			Strs  []string
			Blobs [][]byte
			Addrs []types.Address
		}
		_ = dynABI.UnpackMethod(&dynOut, "TestDyn", data)

		var vars struct {
			MaxBase uint64
			FTarget uint64
			WTarget uint64
			MaxPct  uint8
			Denom   uint8
		}
		_ = plasmaABI.UnpackVariable(&vars, "plasmaVariables", data)
	})
}

// -----------------------------------------------------------------------------
// 5. enode:// & NodeID Parsing Fuzz Target (PR #353)
// -----------------------------------------------------------------------------

func FuzzEnodeParse(f *testing.F) {
	for _, s := range p2p.DefaultSeeders {
		f.Add(s)
	}
	f.Add("")
	f.Add("enode://")
	f.Add("enode://00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000@127.0.0.1:35995")
	f.Add("enode://zzzz@[::1]:35995?discport=35995")

	f.Fuzz(func(t *testing.T, raw string) {
		if en, err := p2p.ParseEnode(raw); err == nil && en != nil {
			// Every parsed Enode MUST have a valid on-curve secp256k1 NodeID.
			if err := crypto.ValidateNodeID64(en.ID[:]); err != nil {
				t.Fatalf("ParseEnode accepted off-curve NodeID: %v", err)
			}
			_ = en.String()
		}
		_, _ = p2p.ParseNodeID(raw)
	})
}

// -----------------------------------------------------------------------------
// 6. Discovery v4 Packet Decode Fuzz Target
// -----------------------------------------------------------------------------

func FuzzDiscoveryV4PacketDecode(f *testing.F) {
	var scalar [32]byte
	scalar[31] = 7
	pk, err := p2p.PrivateKeyFromBytes(scalar[:])
	if err == nil {
		if pkt, _, err := legacy.EncodeDiscV4Packet(pk, 1, rlp.AppendList(nil, rlp.AppendUint64(nil, 4))); err == nil {
			f.Add(pkt)
		}
	}
	f.Add([]byte{})
	f.Add(make([]byte, 97))
	f.Add(make([]byte, 98))
	f.Add(bytes.Repeat([]byte{0xff}, 128))

	f.Fuzz(func(t *testing.T, pkt []byte) {
		fromID, _, _, _, err := legacy.DecodeDiscV4Packet(pkt)
		if err == nil {
			if vErr := crypto.ValidateNodeID64(fromID[:]); vErr != nil {
				t.Fatalf("DecodeDiscV4Packet returned off-curve fromID: %v", vErr)
			}
		}
	})
}

// -----------------------------------------------------------------------------
// 7. RLPx Handshake, ECIES & Frame Decode Fuzz Target
// -----------------------------------------------------------------------------

type memReadConn struct {
	r *bytes.Reader
}

func (c *memReadConn) Read(p []byte) (int, error)  { return c.r.Read(p) }
func (c *memReadConn) Write(p []byte) (int, error) { return len(p), nil }
func (c *memReadConn) Close() error                { return nil }
func (c *memReadConn) LocalAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 35995}
}
func (c *memReadConn) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 40000}
}
func (c *memReadConn) SetDeadline(time.Time) error      { return nil }
func (c *memReadConn) SetReadDeadline(time.Time) error  { return nil }
func (c *memReadConn) SetWriteDeadline(time.Time) error { return nil }

var _ net.Conn = (*memReadConn)(nil)

func FuzzRLPxHandshakeAndFrameDecode(f *testing.F) {
	var scalar [32]byte
	scalar[31] = 11
	localKey, err := p2p.PrivateKeyFromBytes(scalar[:])
	if err != nil {
		f.Fatalf("PrivateKeyFromBytes: %v", err)
	}
	if ct, err := legacy.EncryptECIES(localKey.PublicKey65(), []byte("hello-rlpx")); err == nil {
		f.Add(ct)
	}
	hsRaw := p2p.EncodeProtoHandshake(p2p.ProtoHandshake{
		Version:    p2p.BaseProtocolVersion,
		Name:       "fuzz-node",
		Caps:       []p2p.Cap{{Name: "eth", Version: 61}},
		ListenPort: 35995,
		ID:         localKey.NodeID(),
	})
	f.Add(hsRaw)
	f.Add(p2p.EncodeDiscReason(p2p.DiscSubprotocolError))
	f.Add([]byte{})
	f.Add(make([]byte, 307))

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 64*1024 {
			data = data[:64*1024]
		}
		// 1. ECIES decryption fuzzing.
		_, _ = legacy.DecryptECIES(scalar, data)

		// 2. Full RLPx server auth handshake decode over in-memory conn.
		conn := &memReadConn{r: bytes.NewReader(data)}
		if rlpx, err := legacy.DoEncHandshakeServer(conn, localKey); err == nil && rlpx != nil {
			_, _ = rlpx.ReadMsg()
			_ = rlpx.Close()
		}

		// 3. Base protocol handshake & disc reason RLP decode.
		_, _ = p2p.DecodeProtoHandshake(data)
		_, _ = p2p.DecodeDiscReason(data)
	})
}

// -----------------------------------------------------------------------------
// 8. secp256k1 / BIP-340 / Ed25519 / Bech32 Crypto Verification Fuzz Target
// -----------------------------------------------------------------------------

func FuzzCryptoVerify(f *testing.F) {
	var edSeed [32]byte
	edSeed[0] = 0x19
	edPub, edPriv, _ := crypto.Ed25519KeyPairFromSeed(edSeed[:])
	msg32 := crypto.SHA3256([]byte("zenon-fuzz-msg"))
	edSig, _ := crypto.SignEd25519(edPriv, msg32[:])

	var secPriv [32]byte
	secPriv[31] = 0x2a
	var auxRand [32]byte
	auxRand[0] = 0x55
	secSig, _ := crypto.SignRecoverable(msg32[:], secPriv[:])
	bipSig, _ := crypto.SignBIP340(secPriv[:], msg32[:], auxRand[:])
	secPub65, _ := crypto.ScalarBaseMult(secPriv)

	f.Add([]byte(edPub), msg32[:], edSig[:])
	f.Add(secPub65[1:33], msg32[:], bipSig[:])
	f.Add(secPub65[:], msg32[:], secSig[:])
	f.Add([]byte{}, []byte{}, []byte{})
	f.Add(bytes.Repeat([]byte{0xff}, 65), bytes.Repeat([]byte{0xaa}, 32), bytes.Repeat([]byte{0xbb}, 65))

	f.Fuzz(func(t *testing.T, keyBytes, msg, sig []byte) {
		// Ed25519 verify (PR #350: must NEVER panic on any key/sig length!) + point lock checks.
		_ = crypto.VerifyEd25519(keyBytes, msg, sig)
		_, _ = crypto.DecompressEd25519Point(keyBytes)
		_ = crypto.ValidateEd25519PointLock(keyBytes)

		// secp256k1 pubkey decompression, validation & signature recovery (arbitrary + exact lengths).
		_, _ = crypto.DecompressPubkey(keyBytes)
		_, _, _ = crypto.DecompressPubkeyCoords(keyBytes)
		_ = crypto.ValidateUncompressed65(keyBytes)
		_ = crypto.ValidateNodeID64(keyBytes)

		if pub65, err := crypto.RecoverPubkey(msg, sig); err == nil {
			if vErr := crypto.ValidateUncompressed65(pub65[:]); vErr != nil {
				t.Fatalf("RecoverPubkey returned invalid point: %v", vErr)
			}
		}

		var m32 [32]byte
		copy(m32[:], msg)
		if len(sig) >= 65 {
			if pub65, err := crypto.RecoverPubkey(m32[:], sig[:65]); err == nil {
				if vErr := crypto.ValidateUncompressed65(pub65[:]); vErr != nil {
					t.Fatalf("RecoverPubkey(32,65) returned invalid point: %v", vErr)
				}
			}
		}

		// BIP-340 Schnorr lift_x & verification (raw 32-byte message + arbitrary lengths).
		_, _, _ = crypto.LiftX(keyBytes)
		_ = crypto.VerifyBIP340(keyBytes, msg, sig)
		if len(keyBytes) >= 32 && len(sig) >= 64 {
			_ = crypto.VerifyBIP340(keyBytes[:32], m32[:], sig[:64])
		}

		// Bech32 / Bech32m decode on arbitrary strings.
		if len(msg) <= 256 {
			_, _, _, _ = crypto.DecodeBech32WithVersion(string(msg))
			_, _, _ = crypto.DecodeBech32Bytes(string(msg))
		}
	})
}

// -----------------------------------------------------------------------------
// 9. Verifier AccountBlock & MomentumStatic Fuzz Target
// -----------------------------------------------------------------------------

func FuzzVerifierAccountBlockAndMomentumStatic(f *testing.F) {
	// Prepare a clean in-memory single-genesis MomentumStore snapshot (read-only).
	eng := storage.NewMemEngine()
	defer func() { _ = eng.Close() }()
	nomStore, err := storage.NewVersionedStore(eng, storage.DefaultVersionedOptions())
	if err != nil {
		f.Fatalf("NewVersionedStore: %v", err)
	}
	defer func() { _ = nomStore.Close() }()

	params := common.AlphanetParams()
	ap := chain.NewAccountPool(nomStore)
	mp, err := chain.NewMomentumPool(chain.MomentumPoolConfig{
		NomStore:    nomStore,
		AccountPool: ap,
		Params:      params,
	})
	if err != nil {
		f.Fatalf("NewMomentumPool: %v", err)
	}
	defer func() { _ = mp.Close() }()

	b := seedAccountBlock()
	if raw, err := b.SerializeProto(); err == nil {
		f.Add(raw)
	}
	m := seedMomentum()
	if raw, err := m.SerializeProto(); err == nil {
		f.Add(raw)
	}
	f.Add([]byte{})
	f.Add(bytes.Repeat([]byte{0x0a, 0x20}, 32))

	vctx := verifier.NewPoolContext(mp, ap, params)

	f.Fuzz(func(t *testing.T, data []byte) {
		if ab, err := nom.DeserializeAccountBlockProto(data); err == nil && ab != nil {
			pv := verifier.PreverifyAccountBlock(ab)
			_ = verifier.VerifyAccountBlock(vctx.WithPreverified(pv), ab, true)
			_ = verifier.VerifyAccountBlock(vctx, ab, false)
		}
		if mom, err := nom.DeserializeMomentumProto(data); err == nil && mom != nil {
			pm := verifier.PreverifyMomentum(mom)
			_ = verifier.VerifyMomentumStaticWithPreverified(mom, pm)
			_ = verifier.VerifyMomentumStatic(mom)
		}
	})
}
