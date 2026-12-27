# 03 — Hand-Rolled Consensus Cryptography, Core Types, Wire Codecs & Storage Keys

This document provides the complete, self-contained mathematical and byte-level specification required to implement `internal/crypto`, `internal/types`, `internal/codec`, `internal/nom`, and `internal/storage`'s overlay/patch/versioned-store layer **from scratch in pure Go using only the Go standard library** (zero third-party consensus dependencies and zero copied source code; only `internal/storage/pebble` wraps `github.com/cockroachdb/pebble/v2` as the physical KV engine).

---

## 1. Hand-Rolled Consensus Cryptography (`internal/crypto`)

### 1.1 Keccak-$f[1600]$ Sponge: `SHA3-256` vs. Legacy `Keccak-256`

Zenon uses **two** distinct sponge padding domain bytes over the exact same Keccak-$f[1600]$ permutation:
- **`SHA3-256` (`domain = 0x06`, FIPS-202)**: Used for **all** ledger hashes (`AccountBlock.Hash`, `Momentum.Hash`, `ChangesHash`), `Address` derivation, `ZTS` derivation, ABI 4-byte method selectors, PoW digests, PTLC hash/point locks (`HashTypeSHA3`), Pillar/Bridge/Accelerator storage keys, and RLPx running frame MACs.
- **`Keccak-256` (`domain = 0x01`, pre-FIPS Ethereum)**: Used **exclusively** for:
  1. Legacy DevP2P Discovery v4 packet MACs, signing digests, and Kademlia node-ID distances (`Keccak256(NodeID)`).
  2. Legacy RLPx handshake `authMsg` random-pubkey commitment and session key derivation (`sharedSecret`, `aesSecret`, `macSecret`, `sessionToken`).
  3. Embedded `Bridge` contract EVM message digests (`Keccak256("\x19Ethereum Signed Message:\n32" || Keccak256(msg))` for `UpdateWrapRequest`, `UnwrapToken`, `ChangeTssECDSAPubKey` new-key proof).

#### 1.1.1 State & Parameters (`rate = 136` bytes, `capacity = 64` bytes)
- State array $A[0..24]$ of 25 unsigned 64-bit little-endian lanes (`[25]uint64`), corresponding to $5 \times 5$ coordinates $(x, y) \mapsto A[x + 5y]$ for $x, y \in \{0..4\}$.
- Rate $r = 1088\text{ bits} = 136\text{ bytes}$ ($17$ lanes); output length $= 32\text{ bytes}$ ($4$ lanes).
- **Absorption & Multi-Rate Padding**:
  1. XOR full 136-byte blocks of input into $A[0..16]$ (interpreted as little-endian `uint64` words) and apply `keccakF1600(&A)` after each full block.
  2. For the final partial block $rem$ of length $0 \le L < 136$:
     - Copy $rem[0..L]$ into zeroed buffer `buf[0..136]`.
     - `buf[L] ^= domain` (`0x06` for `SHA3-256`, `0x01` for `Keccak-256`).
     - `buf[135] ^= 0x80` (note: when $L = 135$, both XORs apply to `buf[135]`, yielding `0x86` or `0x81`).
     - XOR `buf[0..136]` into $A[0..16]$ and apply `keccakF1600(&A)`.
  3. **Squeeze**: Serialize $A[0..3]$ in little-endian into `out[0..32]`.
- **Non-Destructive Snapshot (`CloneSum`)**: Because the entire sponge state (`[25]uint64` + `[136]byte` + `pos int`) is a plain value struct with zero pointers, `Sum()` copies the struct by value on the stack, finalizes the copy, and returns `[32]byte`—enabling RLPx's running `egressMAC`/`ingressMAC` and zero-escape ledger hashing (`0 allocs/op`).

#### 1.1.2 Exact 24-Round `keccakF1600` Permutation
For round $ir \in \{0..23\}$:
1. **$\theta$ (Theta)**:
   - For $x \in 0..4$: $C[x] = A[x] \oplus A[x+5] \oplus A[x+10] \oplus A[x+15] \oplus A[x+20]$.
   - For $x \in 0..4$: $D[x] = C[(x+4)\bmod 5] \oplus \operatorname{rotl64}(C[(x+1)\bmod 5],\, 1)$.
   - For $x \in 0..4,\; y \in 0..4$: $A[x+5y] \mathrel{\oplus}= D[x]$.
2. **$\rho$ (Rho) & $\pi$ (Pi)**:
   Starting at $(x, y) = (1, 0)$, `current = A[1]`, for $t = 0..23$:
   - Next index $(x, y) \leftarrow (y, (2x + 3y) \bmod 5)$, shift $s = \frac{(t+1)(t+2)}{2} \bmod 64$:
     - Exact lane rotation offsets $R[0..24]$: `[0, 1, 62, 28, 27, 36, 44, 6, 55, 20, 3, 10, 43, 25, 39, 41, 45, 15, 21, 8, 18, 2, 61, 56, 14]`.
     - Exact $\pi$ source lane permutation: $B[y + 5((2x + 3y)\bmod 5)] = \operatorname{rotl64}(A[x + 5y],\, R[x + 5y])$.
3. **$\chi$ (Chi)**:
   - For each row $y \in 0..4$, $x \in 0..4$: $A[x+5y] = B[x+5y] \oplus \big((\lnot B[((x+1)\bmod 5)+5y]) \land B[((x+2)\bmod 5)+5y]\big)$.
4. **$\iota$ (Iota)**:
   - $A[0] \mathrel{\oplus}= RC[ir]$, with the 24 round constants:
     ```text
     0x0000000000000001, 0x0000000000008082, 0x800000000000808a, 0x8000000080008000,
     0x000000000000808b, 0x0000000080000001, 0x8000000080008081, 0x8000000000008009,
     0x000000000000008a, 0x0000000000000088, 0x0000000080008009, 0x000000008000000a,
     0x000000008000808b, 0x800000000000008b, 0x8000000000008089, 0x8000000000008003,
     0x8000000000008002, 0x8000000000000080, 0x000000000000800a, 0x800000008000000a,
     0x8000000080008081, 0x8000000000008080, 0x0000000080000001, 0x8000000080008008
     ```
- **Reference Test Vectors**:
  - `SHA3-256("")` = `a7ffc6f8bf1ed76651c14756a061d662f580ff4de43b49fa82d80a4b80f8434a`
  - `Keccak-256("")` = `c5d2460186f7233c927e7db2dcc703c0e500b653ca82273b7bfad8045d85a470`

---

### 1.2 Hand-Rolled `RIPEMD-160` (`internal/crypto/ripemd160.go`)

Used in `Swap.RetrieveAssets` and `Pillar.RegisterLegacy` to compute Bitcoin `Hash160(pub) = RIPEMD160(SHA256(compressedPub33))`.

- **Block size**: 64 bytes (`16` little-endian `uint32` words $X[0..15]$).
- **Padding**: Identical to MD4/SHA-256 Merkle-Damgård with **64-bit little-endian bit length**: append `0x80`, zero bytes until byte length $\equiv 56 \pmod{64}$, then `le_u64(bitLen)`.
- **Initial Chaining State**:
  $$h_0 = \texttt{0x67452301},\; h_1 = \texttt{0xefcdab89},\; h_2 = \texttt{0x98badcfe},\; h_3 = \texttt{0x10325476},\; h_4 = \texttt{0xc3d2e1f0}$$
- **Boolean Round Functions** ($j \in 0..79$, round $r = \lfloor j/16 \rfloor \in 0..4$):
  - $f_0(x,y,z) = x \oplus y \oplus z$
  - $f_1(x,y,z) = (x \land y) \lor (\lnot x \land z)$
  - $f_2(x,y,z) = (x \lor \lnot y) \oplus z$
  - $f_3(x,y,z) = (x \land z) \lor (y \land \lnot z)$
  - $f_4(x,y,z) = x \oplus (y \lor \lnot z)$
  - Left line uses $f_r$ with constants $K_L = [\texttt{0x00000000}, \texttt{0x5a827999}, \texttt{0x6ed9eba1}, \texttt{0x8f1bbcdc}, \texttt{0xa953fd4e}]$.
  - Right line uses $f_{4-r}$ with constants $K_R = [\texttt{0x50a28be6}, \texttt{0x5c4dd124}, \texttt{0x6d703ef3}, \texttt{0x7a6d76e9}, \texttt{0x00000000}]$.
- **Message Word Selection & Rotation Tables ($j = 0..79$)**:
  - `rL`:
    - $0..15$: `0,1,2,3,4,5,6,7,8,9,10,11,12,13,14,15`
    - $16..31$: `7,4,13,1,10,6,15,3,12,0,9,5,2,14,11,8`
    - $32..47$: `3,10,14,4,9,15,8,1,2,7,0,6,13,11,5,12`
    - $48..63$: `1,9,11,10,0,8,12,4,13,3,7,15,14,5,6,2`
    - $64..79$: `4,0,5,9,7,12,2,10,14,1,3,8,11,6,15,13`
  - `rR`:
    - $0..15$: `5,14,7,0,9,2,11,4,13,6,15,8,1,10,3,12`
    - $16..31$: `6,11,3,7,0,13,5,10,14,15,8,12,4,9,1,2`
    - $32..47$: `15,5,1,3,7,14,6,9,11,8,12,2,10,0,4,13`
    - $48..63$: `8,6,4,1,3,11,15,0,5,12,2,13,9,7,10,14`
    - $64..79$: `12,15,10,4,1,5,8,7,6,2,13,14,0,3,9,11`
  - `sL`:
    - $0..15$: `11,14,15,12,5,8,7,9,11,13,14,15,6,7,9,8`
    - $16..31$: `7,6,8,13,11,9,7,15,7,12,15,9,11,7,13,12`
    - $32..47$: `11,13,6,7,14,9,13,15,14,8,13,6,5,12,7,5`
    - $48..63$: `11,12,14,15,14,15,9,8,9,14,5,6,8,6,5,12`
    - $64..79$: `9,15,5,11,6,8,13,12,5,12,13,14,11,8,5,6`
  - `sR`:
    - $0..15$: `8,9,9,11,13,15,15,5,7,7,8,11,14,14,12,6`
    - $16..31$: `9,13,15,7,12,8,9,11,7,7,12,7,6,15,13,11`
    - $32..47$: `9,7,15,11,8,6,6,14,12,13,5,14,13,13,7,5`
    - $48..63$: `15,5,8,11,14,14,6,14,6,9,12,9,12,5,15,8`
    - $64..79$: `8,5,12,9,12,5,14,6,8,13,6,5,15,13,11,11`
- **Block Compression**:
  Initialize $(A_L, B_L, C_L, D_L, E_L) = (A_R, B_R, C_R, D_R, E_R) = (h_0, h_1, h_2, h_3, h_4)$.
  For $j = 0..79$ (all additions wrapping mod $2^{32}$):
  - $T = \operatorname{rotl32}(A_L + f_{\lfloor j/16 \rfloor}(B_L, C_L, D_L) + X[r_L[j]] + K_L[\lfloor j/16 \rfloor],\; s_L[j]) + E_L$; $(A_L, B_L, C_L, D_L, E_L) \leftarrow (E_L, T, B_L, \operatorname{rotl32}(C_L, 10), D_L)$.
  - $T = \operatorname{rotl32}(A_R + f_{4-\lfloor j/16 \rfloor}(B_R, C_R, D_R) + X[r_R[j]] + K_R[\lfloor j/16 \rfloor],\; s_R[j]) + E_R$; $(A_R, B_R, C_R, D_R, E_R) \leftarrow (E_R, T, B_R, \operatorname{rotl32}(C_R, 10), D_R)$.
  Combine:
  $$T = h_1 + C_L + D_R;\; h_1 = h_2 + D_L + E_R;\; h_2 = h_3 + E_L + A_R;\; h_3 = h_4 + A_L + B_R;\; h_4 = h_0 + B_L + C_R;\; h_0 = T$$
- **Output**: 20 bytes `le_u32(h_0) || le_u32(h_1) || le_u32(h_2) || le_u32(h_3) || le_u32(h_4)`.
- **Test Vector**: `RIPEMD160("")` = `9c1185a5c5e9fc54612808977ee8f548b2258d31`.

---

### 1.3 Ed25519 Signatures & Hand-Rolled Twisted Edwards Point Validation (`internal/crypto/ed25519.go`)

#### 1.3.1 Signature Verification (`VerifyEd25519`)
- Wraps Go standard library `crypto/ed25519.Verify` with **mandatory pre-checks**:
  - If `len(pubKey) != 32 || len(sig) != 64`: return `false` (**never panic**; stdlib `ed25519.Verify` panics when `len(publicKey) != 32` — PR #350!).
  - Uses Go stdlib's RFC 8032 cofactorless verification equation ($[S]B = R + [k]A$ with canonical $S < \ell$, canonical encoding of $A$ and $R$).

#### 1.3.2 Twisted Edwards Point Validation for PTLC (`PointTypeED25519 = 0`)
`Ptlc.Create` and `Ptlc.CreateWithReclaimLock` require validating a 32-byte `pointLock` (and optional `reclaimLock`) as a canonical non-small-order Ed25519 point **without** importing `filippo.io/edwards25519`:
- **Field**: $\mathbb{F}_p$ with $p = 2^{255} - 19$. Curve: $-x^2 + y^2 = 1 + d x^2 y^2 \pmod p$, where $d = -121665 \cdot 121666^{-1} \bmod p = \texttt{0x52036cee2b6ffe738cc740797779e89800700a4d4141d8ab75eb4dca135978a3}$.
- **Decompression (`DecompressEd25519Point(b[0..32])` — Exact `filippo.io/edwards25519.Point.SetBytes` Semantics!)**:
  1. Require `len(b) == 32`. Extract sign bit $s = (b[31] \gg 7) \in \{0, 1\}$, clear bit 7 of `b[31]`, and interpret `b` as 255-bit little-endian integer $y_{\text{raw}}$, reducing modulo $p$: $y = y_{\text{raw}} \bmod p$ *(matching `edwards25519/field.Element.SetBytes`, which accepts $y_{\text{raw}} \in [p, 2^{255}-1]$ and $(x = 0, s = 1)$, unlike `SetCanonicalBytes`!)*.
  2. Compute $u = (y^2 - 1) \bmod p$ and $v = (d \cdot y^2 + 1) \bmod p$.
  3. Recover candidate root via RFC 8032 §5.1.3 ($p \equiv 5 \pmod 8$):
     $$x_0 = u \cdot v^3 \cdot \big(u \cdot v^7\big)^{(p-5)/8} \bmod p$$
  4. Check $v \cdot x_0^2 \bmod p$:
     - If $\equiv u \pmod p$: $x = x_0$.
     - Else if $\equiv (p - u) \pmod p$: $x = x_0 \cdot \sqrt{-1} \bmod p$, where $\sqrt{-1} = 2^{(p-1)/4} \bmod p = \texttt{0x2b8324804fc1df0b2b4d00993dfbd7a72f431806ad2fe478c4ee1b274a0ea0b0}$.
     - Else: **reject** (`ErrInvalidPointLock` — $y$ is not on the curve).
  5. Parity adjustment: If $(x \bmod 2) \ne s$, set $x = (p - x) \bmod p$ *(note: when $x = 0$ and $s = 1$, $(p - 0) \bmod p = 0$ is accepted by `Point.SetBytes`)*.
  6. Extended coordinates: $P = (X: x,\; Y: y,\; Z: 1,\; T: x\cdot y \bmod p)$.
- **Small-Order Subgroup Rejection (`IsTorsionFreeOrLargeOrder`)**:
  Compute three point doublings $P_8 = [8]P = \operatorname{dbl}(\operatorname{dbl}(\operatorname{dbl}(P)))$ using extended Twisted Edwards doubling:
  - $A = X^2,\; B = Y^2,\; C = 2 Z^2,\; H = A + B,\; E = H - (X + Y)^2,\; G = A - B,\; F = C + G$
  - $(X', Y', Z', T') = (E \cdot F,\; G \cdot H,\; F \cdot G,\; E \cdot H) \pmod p$.
  - **Reject** iff $P_8$ is the neutral identity point $(0, 1)$, i.e. $X_8 \equiv 0 \pmod p \land Y_8 \equiv Z_8 \pmod p$ (which rejects all 8 torsion points of orders $1, 2, 4, 8$).

---

### 1.4 Hand-Rolled `secp256k1` & `BIP-340 Schnorr` (`internal/crypto/secp256k1*.go`, `internal/crypto/bip340.go`)

#### 1.4.1 Curve Constants
- Prime field modulus: $p = 2^{256} - 2^{32} - 977 = \texttt{0xfffffffffffffffffffffffffffffffffffffffffffffffffffffffefffffc2f}$ (note $p \equiv 3 \pmod 4$).
- Curve equation: $y^2 = x^3 + 7 \pmod p$.
- Group order: $n = \texttt{0xfffffffffffffffffffffffffffffffebaaedce6af48a03bbfd25e8cd0364141}$.
- Generator $G = (G_x, G_y)$:
  - $G_x = \texttt{0x79be667ef9dcbbac55a06295ce870b07029bfcdb2dce28d959f2815b16f81798}$
  - $G_y = \texttt{0x483ada7726a3c4655da4fbfc0e1108a8fd17b448a68554199c47d08ffb10d4b8}$

#### 1.4.2 Public Key Decompression & Compression
- **`DecompressPubkey(pub33)`**:
  1. Require `len(pub33) == 33` and `pub33[0] \in {0x02, 0x03}`.
  2. Parse $x = \operatorname{BE\_u256}(\text{pub33}[1..33])$. **Reject** if $x = 0$ or $x \ge p$.
  3. Compute $c = (x^3 + 7) \bmod p$ and candidate root $y = c^{(p+1)/4} \bmod p$.
  4. **Reject** if $y^2 \bmod p \ne c$.
  5. If $(y \bmod 2) \ne (\text{pub33}[0] \mathbin{\&} 1)$, set $y = p - y$.
  6. Return affine $(x, y)$ (65-byte uncompressed encoding is `0x04 || BE_u256(x) || BE_u256(y)`).
- **`ValidateUncompressed65(pub65)` / `ValidateNodeID64(pub64)`**:
  - Require $0 < x < p$, $0 < y < p$, and $y^2 \equiv x^3 + 7 \pmod p$.
- **`CompressPubkey(x, y)`**:
  - Return `(0x02 + byte(y & 1)) || BE_u256(x)` (33 bytes).

#### 1.4.3 Recoverable ECDSA (`RecoverPubkey(msg32, sig65)` — Critical Consensus Rules!)
Used across `Swap.RetrieveAssets`, `Pillar.RegisterLegacy`, `Bridge` TSS & guardian multi-sig verification, and DevP2P Discovery/RLPx:
1. Require `len(msg32) == 32` and `len(sig65) == 65`.
2. Parse $r = \operatorname{BE\_u256}(\text{sig65}[0..32])$, $s = \operatorname{BE\_u256}(\text{sig65}[32..64])$, $v = \text{sig65}[64]$.
3. **CRITICAL CONSENSUS INVARIANTS**:
   - Require $1 \le r < n$ and $1 \le s < n$. **High-$S$ signatures ($s > n/2$) MUST BE ACCEPTED** in `RecoverPubkey` unless a specific caller explicitly restricts $v$ or $s$! (In `go-ethereum/crypto/secp256k1` C/Go `RecoverPubkey`, `ValidateSignatureValues(..., homestead=false)` allows any $s \in [1, n-1]$ and $v \in \{0, 1, 2, 3\}$.)
   - Require $v \in \{0, 1, 2, 3\}$ (note: `Swap` and `RegisterLegacy` map Bitcoin signature header byte $H \in [27, 34]$ via $v = H - 31$ after requiring compressed header $H \in [31, 34]$; `Bridge` uses $v \in \{0, 1\}$ or normalizes `27/28` where specified in [07-EMBEDDED-CONTRACTS-EXTENDED.md](./07-EMBEDDED-CONTRACTS-EXTENDED.md)).
4. Compute $x = r + (v \gg 1) \cdot n$:
   - If $x \ge p$, **reject**.
5. Lift $x$ to curve point $R = (x, y_R)$ with parity $(y_R \bmod 2) == (v \mathbin{\&} 1)$ (reject if $x^3 + 7$ has no square root mod $p$).
6. Let $e = \operatorname{BE\_u256}(\text{msg32}) \bmod n$, $r^{-1} = r^{n-2} \bmod n$, $u_1 = (-e \cdot r^{-1}) \bmod n = ((n - e) \cdot r^{-1}) \bmod n$, $u_2 = (s \cdot r^{-1}) \bmod n$.
7. Compute Jacobian linear combination $Q = [u_1]G + [u_2]R$.
8. If $Q = \mathcal{O}$ (point at infinity), **reject**; else convert $Q$ to affine $(Q_x, Q_y)$ and return `0x04 || BE_u256(Q_x) || BE_u256(Q_y)`.

#### 1.4.4 Scalar Base Multiplication for PTLC (`PointTypeSecp256k1 = 2`)
Used in `Ptlc.Unlock(id, preimageScalar)`:
1. Require `len(scalar) == 32`. Parse $k = \operatorname{BE\_u256}(\text{scalar})$.
2. **Strict Range Check**: Reject with `ErrInvalidPointScalar` if $k = 0$ or $k \ge n$!
3. Compute $P = [k]G$, compress to 33 bytes `CompressPubkey(P_x, P_y)`, and compare constant-time to the stored 33-byte `PointLock` (`ErrInvalidPointScalar` on mismatch).

#### 1.4.5 Hand-Rolled BIP-340 Schnorr Verification (`PointTypeBIP340 = 1`)
Used in `Ptlc.Unlock` (64-byte signature over 32-byte `SHA3-256` unlock digest) and `Ptlc.ReclaimWithSignature` (64-byte signature over 32-byte `SHA3-256` reclaim digest):
1. **Inputs**: 32-byte x-only public key `pk[0..32]`, **raw 32-byte message `m[0..32]`** (**NEVER** pre-hash `m` with SHA-256!), 64-byte signature `sig[0..64]`.
2. **`lift_x(pk)`**:
   - Parse $x = \operatorname{BE\_u256}(\text{pk})$. If $x \ge p$ (note $x = 0$ has $0^3+7=7$ which is a non-residue mod $p$), fail (`ErrInvalidPointLock` during lock creation).
   - Compute $c = (x^3 + 7) \bmod p$, $y_0 = c^{(p+1)/4} \bmod p$; if $y_0^2 \bmod p \ne c$, fail.
   - Select **even** $y$: $P = (x,\; (y_0 \bmod 2 == 0) \mathbin{?} y_0 : p - y_0)$.
3. **Spork-Gated Challenge Reduction (`VerifyBIP340` vs. `VerifyBIP340Strict`)**:
   - Require `len(pk) == 32 && len(m) == 32 && len(sig) == 64`.
   - Lift $P = \operatorname{lift\_x}(\text{pk})$; if invalid, return `false`.
   - Parse $r = \operatorname{BE\_u256}(\text{sig}[0..32])$ and $s = \operatorname{BE\_u256}(\text{sig}[32..64])$.
   - If $r \ge p$ or $s \ge n$: return `false`.
   - Compute precomputed BIP-340 challenge tag hash $T_{\text{chal}} = \operatorname{SHA256}(\texttt{"BIP0340/challenge"}) = \texttt{7bb52d7a9fef58323eb1bf7a407db382d2f3f2d81bb1224f49fe518f6d48d37c}$ and raw 256-bit challenge $e_{\text{raw}} = \operatorname{BE\_u256}\!\big(\operatorname{SHA256}(T_{\text{chal}} \mathbin{\|} T_{\text{chal}} \mathbin{\|} \text{sig}[0..32] \mathbin{\|} \text{pk}[0..32] \mathbin{\|} \text{m}[0..32])\big)$:
     - **Pre-`DynamicPlasmaSpork` (`VerifyBIP340`)**: matches `btcec/v2/schnorr.Verify` historical quirk by returning `false` whenever $e_{\text{raw}} \ge n$; otherwise $e = e_{\text{raw}}$.
     - **Post-`DynamicPlasmaSpork` (`VerifyBIP340Strict`, `0.0.11` consensus hardening)**: reduces modulo $n$ per BIP-340: $e = e_{\text{raw}} \bmod n$.
   - Compute $R = [s]G + [n - e]P$ (with `[n - e]P = O` when $e == 0$).
   - Fail (`false`) if $R = \mathcal{O}$, or $(R_y \bmod 2) \ne 0$ (odd $y$), or $R_x \ne r$. Otherwise return `true`.

---

### 1.5 Hand-Rolled Bech32 / Bech32m & Base64 (`internal/crypto/bech32.go`)

#### 1.5.1 Bech32 / Bech32m Exact Rules (`btcutil/bech32` Compatibility)
- **Charset**: `"qpzry9x8gf2tvdw0s3jn54khce6mua7l"` (32 characters, values `0..31`).
- **Polymod Generator**: `GEN = [0x3b6a57b2, 0x26508e6d, 0x1ea119fa, 0x3d4233dd, 0x2a1462b3]`.
- **Encoding (`EncodeBech32(hrp, data5)`)**: Always emits **BIP-173 Bech32** (`checksumConst = 1`), lowercase.
- **Decoding (`DecodeBech32Any(str)`) — CRITICAL DUAL-CHECKSUM + `pad=true` QUIRK**:
  1. Reject mixed case (`hasLower && hasUpper`), strings shorter than `8` chars or longer than `90` chars, or ASCII bytes outside `[33..126]`. Lowercase input.
  2. Split at last `'1'` (`pos >= 1` and `pos + 7 <= len(str)`).
  3. Map data characters to 5-bit values and verify `polymod(hrpExpand(hrp) || values)` equals **EITHER `1` (Bech32) OR `0x2bc830a3` (Bech32m)**! (`btcutil/bech32.Decode` accepts both without distinguishing version.)
  4. Strip the 6 checksum values and convert 5-bit groups to 8-bit bytes using **`ConvertBits(data5, fromBits=5, toBits=8, pad=true)`**!
     - Because `pad=true` flushes any remaining `< 8` residual bits (even non-zero!) as an extra byte, **length validation (`len == 20` for `Address`, `len == 10` for `ZTS`) MUST run AFTER `ConvertBits(..., pad=true)`**:
       - `Address`: 20 bytes = 160 bits = exact 32 five-bit chars (`0` leftover bits; `40`-char string `"z1..."`).
       - `ZTS`: 10 bytes = 80 bits = exact 16 five-bit chars (`0` leftover bits; `26`-char string `"zts1..."`). Any trailing 5-bit char produces an 11th byte under `pad=true` and is rejected by `len != 10`.

#### 1.5.2 Go Standard Base64 Compatibility (`encoding/base64.StdEncoding`)
Used in `Swap`, `Pillar.RegisterLegacy`, `Bridge`, and JSON `[]byte` fields:
- Uses Go's `base64.StdEncoding.DecodeString` directly (from Go stdlib!).
- Note for cross-language test vectors: Go's `StdEncoding` strips embedded `\r` and `\n` before decoding and ignores non-zero unused trailing bits before `'='` padding.

---

### 1.6 Wallet Primitives (`internal/crypto`, `internal/wallet`)
1. **BIP-39 (`internal/crypto/bip39.go`, `internal/crypto/pbkdf2.go`)**: Embedded 2,048-word English wordlist; 128-bit (16B + 4-bit SHA-256 checksum = 12 words) and 256-bit (32B + 8-bit SHA-256 checksum = 24 words) entropy; `Seed = PBKDF2SHA512([]byte(mnemonic), []byte("mnemonic"), iter=2048, outLen=64)` accepting zeroizable `[]byte` password/salt buffers directly over stdlib `crypto/hmac` + `crypto/sha512` (never forcing immutable Go `string` copies of secret mnemonics).
2. **SLIP-0010 Ed25519 (`internal/crypto/slip0010.go`)**: Master `HMAC-SHA512("ed25519 seed", seed)`; hardened child `HMAC-SHA512(chainCode, 0x00 || key32 || be_u32(index))` along `m/44'/73404'/i'` (`0x8000002c / 0x80011ebc / 0x80000000+i`).
3. **Argon2id (`RFC 9106`, `internal/wallet`)**: Standard `golang.org/x/crypto/argon2.IDKey` (`v = 0x13`, `type = 2`, `t = 1`, `m = 65536` KiB, `p = 4` lanes, `tagLen = 32`, `saltLen = 16`), isolated inside non-consensus `internal/wallet` and followed immediately by `debug.FreeOSMemory()` to return the 64 MiB Argon2id scratch arena to the OS.
4. **AES-256-GCM**: Go stdlib `crypto/aes` + `crypto/cipher.NewGCM` with 12-byte nonce and **5-byte AAD `"zenon"`** (`0x7a656e6f6e`).

---

## 2. Stack-Allocated `Uint256` & Signed Integer Division Rules (`internal/common`)

### 2.1 Zero-Alloc `Uint256` (`[4]uint64` Little-Endian Limbs)
- Replaces `*big.Int` across all balances, token supplies, pillar weights, plasma totals, PoW targets, and ABI words. Provides both checked 256-bit arithmetic (`Add`, `Sub`, `Mul` returning overflow/borrow flags used post-`DynamicPlasmaSpork` by `internal/vm/contracts/abi_common/arith.go` under `IsConsensusHardeningEnforced`) and explicit modulo-$2^{256}$ wrapping helpers (`AddMod256`, `SubMod256`, `MulMod256`, `FromBigIntMod256`) where pre-spork ABI/EVM 256-bit truncation semantics are required.
- **Serialization Conversions**:
  - **`ToBytes32()` (`BigIntToBytes` equivalent)**: Always writes fixed **32-byte big-endian** (`[32]byte`, `0` $\mapsto$ 32 zero bytes). Used in `AccountBlock.ComputeHash`, `AccountBlockProto.amount`, `AccountStore` balances (`0x03 || zts`), `AccountStore` `chainPlasma` (`0x05`), and **`MomentumStore` ZNN balance (`0x08 || addr`)**!
  - **`ToMinimalBytes()` (`big.Int.Bytes()` equivalent)**: Strips leading `0x00` bytes; **`0` encodes as empty slice `[]` (0 bytes)**! Used in **RLP `Amount`**, **`ChainCache` values** (`0x03,0x00` and `0x03,0x01`), **`ConsensusPointProto`** (`totalWeight`, `ProducerDetailProto.weight`), and **`PillarDelegationProto.weight`**.

### 2.2 Two Distinct Integer Division Operations (Consensus-Critical!)
- **Truncated Division (`TruncDiv`, Go `big.Int.Quo`)**: Rounds quotient **toward $0$** ($\operatorname{trunc}(-7 / 20) = 0$). Used in legacy PoW `GetTargetByDifficultyLegacy`, `CompoundPoints` weight averaging, and all reward pro-rata splits.
- **Euclidean Floor Division (`FloorDiv`, Go `big.Int.Div` for $b > 0$)**: Rounds quotient **toward $-\infty$**:
  $$\operatorname{FloorDiv}(a, b) = \begin{cases} \lfloor a / b \rfloor & \text{if } a \ge 0 \\ -\left\lfloor \dfrac{(-a) + b - 1}{b} \right\rfloor & \text{if } a < 0 \end{cases}$$
  For example, $\operatorname{FloorDiv}(-1, 20) = -1$ (NOT $0$!). **MUST** be used for both divisions in Dynamic Plasma `NextResourcePrice` whenever usage $U < \text{target } T$.

### 2.3 Core Identifiers, Well-Known Addresses & Canonical `ComputeHash()` Preimages (`internal/types`, `internal/nom`)

1. **`Address` (`[20]byte`, Bech32 HRP `"z"`, 40 chars)** & **`ZTS` (`[10]byte`, Bech32 HRP `"zts"`, 26 chars)**:
   - Class byte `addr[0]`: `0x00` = User (`PubKeyToAddress(ed25519Pub32) = [0x00] || SHA3-256(pub32)[0..19]`), `0x01` = Embedded Contract (`IsEmbeddedAddress(a) == (a[0] == 0x01)`).
   - `ZeroAddress`: `0x0000000000000000000000000000000000000000` (`z1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqsggv2f`).
   - `ZeroTokenStandard`: `0x00000000000000000000` (`zts1qqqqqqqqqqqqqqqqtq587y`).
   - `ZnnTokenStandard`: `0x14e66318c6318c6318c6` (`zts1znnxxxxxxxxxxxxx9z4ulx`).
   - `QsrTokenStandard`: `0x04066318c6318c6318c6` (`zts1qsrxxxxxxxxxxxxxmrhjll`).
   - Issued ZTS: `SHA3-256(issuingSendBlockHash[0..32])[0..10]`.
   - **All 12 Embedded Contract Addresses & Governance Addresses**:

     | Constant | Bech32 | Raw 20-Byte Hex |
     |---|---|---|
     | `PlasmaContract` | `z1qxemdeddedxplasmaxxxxxxxxxxxxxxxxsctrp` | `0x01b3b6e5adcb4c1ff61be98c6318c6318c6318c6` |
     | `PillarContract` | `z1qxemdeddedxpyllarxxxxxxxxxxxxxxxsy3fmg` | `0x01b3b6e5adcb4c127ffd198c6318c6318c6318c6` |
     | `TokenContract` | `z1qxemdeddedxt0kenxxxxxxxxxxxxxxxxh9amk0` | `0x01b3b6e5adcb4cb7db33318c6318c6318c6318c6` |
     | `SentinelContract` | `z1qxemdeddedxsentynelxxxxxxxxxxxxxwy0r2r` | `0x01b3b6e5adcb4d0ccd649e7e6318c6318c6318c6` |
     | `SwapContract` | `z1qxemdeddedxswapxxxxxxxxxxxxxxxxxxl4yww` | `0x01b3b6e5adcb4d077426318c6318c6318c6318c6` |
     | `StakeContract` | `z1qxemdeddedxstakexxxxxxxxxxxxxxxxjv8v62` | `0x01b3b6e5adcb4d05f6d9318c6318c6318c6318c6` |
     | `SporkContract` | `z1qxemdeddedxsp0rkxxxxxxxxxxxxxxxx956u48` | `0x01b3b6e5adcb4d00bc76318c6318c6318c6318c6` |
     | `LiquidityContract` | `z1qxemdeddedxlyquydytyxxxxxxxxxxxxflaaae` | `0x01b3b6e5adcb4df2038469164318c6318c6318c6` |
     | `AcceleratorContract` | `z1qxemdeddedxaccelerat0rxxxxxxxxxxp4tk22` | `0x01b3b6e5adcb4ddc633fc8fab78cc6318c6318c6` |
     | `HtlcContract` | `z1qxemdeddedxhtlcxxxxxxxxxxxxxxxxxygecvw` | `0x01b3b6e5adcb4d75ff06318c6318c6318c6318c6` |
     | `PtlcContract` | `z1qxemdeddedxptlcxxxxxxxxxxxxxxxxx6lqady` | `0x01b3b6e5adcb4c15ff06318c6318c6318c6318c6` |
     | `BridgeContract` | `z1qxemdeddedxdrydgexxxxxxxxxxxxxxxmqgr0d` | `0x01b3b6e5adcb4cd191a8c98c6318c6318c6318c6` |
     | `InitialBridgeAdministrator` | `z1qr9vtwsfr2n0nsxl2nfh6l5esqjh2wfj85cfq9` | `0x00cac5ba091aa6f9c0df54d37d7e998025753932` |
     | `CommunitySporkAddress` | `z1qqvwzz2xq7q5gwk6uhcddgrpxlfcyzc8rsu82s` | `0x0018e109460781443adae5f0d6a06137d3820b07` |

2. **`HashHeight.Bytes()` (40B) vs. `AccountHeader.Bytes()` (60B) — Opposite Field Order!**:
   - `HashHeight.Bytes()`: `Hash[32] || be_u64(Height)[8]` (`Hash` **before** `Height`).
   - `AccountHeader.Bytes()`: `Address[20] || be_u64(Height)[8] || Hash[32]` (`Height` **before** `Hash`!). `MomentumContent` sorts headers ascending by `bytes.Compare(hdrA.Bytes(), hdrB.Bytes())`.
3. **`AccountBlock.ComputeHash()` (`306`-Byte Fixed Preimage $\to$ `SHA3-256`)**:
   $$\begin{aligned}
   \text{Hash} = \operatorname{SHA3-256}\Big(&\operatorname{be\_u64}(\text{Version})[8] \mathbin{\|} \operatorname{be\_u64}(\text{ChainIdentifier})[8] \mathbin{\|} \operatorname{be\_u64}(\text{BlockType})[8] \\
   &\mathbin{\|} \text{PreviousHash}[32] \mathbin{\|} \operatorname{be\_u64}(\text{Height})[8] \mathbin{\|} \text{MomentumAcknowledged.Hash}[32] \mathbin{\|} \operatorname{be\_u64}(\text{MomentumAcknowledged.Height})[8] \\
   &\mathbin{\|} \text{Address}[20] \mathbin{\|} \text{ToAddress}[20] \mathbin{\|} \text{Amount.ToBytes32()}[32] \mathbin{\|} \text{TokenStandard}[10] \\
   &\mathbin{\|} \text{FromBlockHash}[32] \mathbin{\|} \operatorname{SHA3-256}(d_0.\text{Hash} \mathbin{\|} d_1.\text{Hash} \mathbin{\|} \dots)[32] \mathbin{\|} \operatorname{SHA3-256}(\text{Data})[32] \\
   &\mathbin{\|} \operatorname{be\_u64}(\text{FusedPlasma})[8] \mathbin{\|} \operatorname{be\_u64}(\text{Difficulty})[8] \mathbin{\|} \text{Nonce}[8]\Big)
   \end{aligned}$$
   *(Note: When `len(DescendantBlocks) == 0`, the 12th field is `SHA3-256("")` = `a7ffc6f8...`, **NOT** `ZeroHash`! `BasePlasma`, `TotalPlasma`, `ChangesHash`, `PublicKey`, and `Signature` are excluded.)*
4. **`Momentum.ComputeHash()` (`160` Bytes for `Version == 1`; `176` Bytes for `Version >= 2` $\to$ `SHA3-256`)**:
   - Base 160B $P_1$: `be_u64(Version)[8] || be_u64(ChainIdentifier)[8] || PreviousHash[32] || be_u64(Height)[8] || be_u64(TimestampUnix)[8] || SHA3-256(Data)[32] || SHA3-256(hdr_0.Bytes60 || hdr_1.Bytes60 || ...)[32] || ChangesHash[32]`.
   - If `Version >= 2`: append `be_u64(NextFusionPrice)[8] || be_u64(NextWorkPrice)[8]` (`176` bytes total).

---

## 3. Canonical Wire & Persistence Codecs (`internal/codec`)

### 3.1 Iterative Protobuf v3 Schemas (Database & Hash-Cache Wire Format)

All Protobuf messages use standard Protobuf v3 wire encoding (`varint = 0`, `length-delimited = 2`, `fixed32 = 5`), omitting fields equal to their proto3 zero/empty default (`0`, `""`, `[]`, `nil` submessage — note however how `go-zenon` populates non-nil submessages below!).

#### 3.1.1 Primitive Submessages (`types` package)
- `AddressProto`: `bytes address = 1;` (20 bytes; `Proto()` always allocates `&AddressProto{Address: a[:]}`, even for `ZeroAddress`!).
- `HashProto`: `bytes hash = 1;` (32 bytes; `Proto()` always allocates `&HashProto{Hash: h[:]}`, even for `ZeroHash`!).
- `HashHeightProto`: `HashProto hash = 1; uint64 height = 2;` (`height == 0` omitted by proto3 varint default; `hash` submessage always present with 32 bytes).
- `AccountHeaderProto`: `AddressProto address = 1; HashHeightProto hashHeight = 2;`.

#### 3.1.2 `AccountBlockProto` (`nom` package — **NOTE: Tag `16` Is Intentionally Skipped!**)

| Tag | Wire Type | Name | Encoding & Validation Rules |
|---|---|---|---|
| `1` | `0` (varint) | `version` | `uint64` |
| `2` | `0` (varint) | `chainIdentifier` | `uint64` |
| `3` | `0` (varint) | `blockType` | `uint64` (`1..5`) |
| `4` | `2` (len) | `hash` | `HashProto` (`len(hash) == 32` required on `DeProto`) |
| `5` | `2` (len) | `previousHash` | `HashProto` (`len == 32`) |
| `6` | `0` (varint) | `height` | `uint64` |
| `7` | `2` (len) | `momentumAcknowledged` | `HashHeightProto` |
| `8` | `2` (len) | `address` | `AddressProto` (`len == 20`) |
| `9` | `2` (len) | `toAddress` | `AddressProto` (`len == 20`) |
| `10` | `2` (len) | `amount` | `bytes`: `BigIntToBytes` (32B BE left-padded; `0` writes 32 zero bytes! On `DeProto`, `len > 32` rejected!) |
| `11` | `2` (len) | `tokenStandard` | `bytes`: 10 raw ZTS bytes (`len == 10` required) |
| `12` | `2` (len) | `fromBlockHash` | `HashProto` (`len == 32`) |
| `13` | `2` (len) | `descendantBlocks` | `repeated AccountBlockProto` (**MUST** encode/decode/clone/compare **iteratively** with explicit heap stack up to `MaxDescendantDepth = 10,000`!) |
| `14` | `2` (len) | `data` | `bytes` |
| `15` | `0` (varint) | `fusedPlasma` | `uint64` |
| *(16)* | — | *(SKIPPED)* | **Tag 16 does not exist! Unknown tags are skipped on decode.** |
| `17` | `0` (varint) | `difficulty` | `uint64` |
| `18` | `2` (len) | `nonce` | `bytes`: 8 raw bytes (`len == 8` required) |
| `19` | `0` (varint) | `basePlasma` | `uint64` |
| `20` | `0` (varint) | `totalPlasma` | `uint64` |
| `21` | `2` (len) | `changesHash` | `HashProto` (`len == 32`) |
| `22` | `2` (len) | `publicKey` | `bytes` (empty omitted; user blocks 32B) |
| `23` | `2` (len) | `signature` | `bytes` (empty omitted; user blocks 64B) |

#### 3.1.3 `MomentumProto` (`nom` package)

| Tag | Wire Type | Name | Encoding Rules |
|---|---|---|---|
| `1` | `0` | `version` | `uint64` (`1` or `2`) |
| `2` | `0` | `chainIdentifier` | `uint64` |
| `3` | `2` | `hash` | `HashProto` (32B) |
| `4` | `2` | `previousHash` | `HashProto` (32B) |
| `5` | `0` | `height` | `uint64` |
| `6` | `0` | `timestamp` | `uint64` (Unix seconds UTC) |
| `7` | `2` | `data` | `bytes` |
| `8` | `2` | `content` | `repeated AccountHeaderProto` |
| `9` | `2` | `changesHash` | `HashProto` (32B) |
| `10` | `2` | `publicKey` | `bytes` |
| `11` | `2` | `signature` | `bytes` |
| `12` | `0` | `nextFusionPrice` | `uint64` (`0` omitted in v1) |
| `13` | `0` | `nextWorkPrice` | `uint64` (`0` omitted in v1) |

#### 3.1.4 Consensus DB Protobufs (`consensus/storage` — **NOTE `fixed32`!**)
- `PillarDelegationProto`:
  - `bytes producingAddress = 1;` (20B)
  - `string name = 2;`
  - `bytes weight = 3;` (minimal big-endian `ToMinimalBytes()`, empty for `0`)
- `ElectionDataProto`:
  - `repeated bytes producers = 1;` (each 20B)
  - `repeated PillarDelegationProto delegations = 2;`
- `ProducerDetailProto`:
  - `string name = 1;`
  - **`fixed32 factualNum = 2;`** (**Wire type `5`**, 4-byte little-endian — **NOT** varint!)
  - **`fixed32 expectedNum = 3;`** (**Wire type `5`**, 4-byte little-endian — **NOT** varint!)
  - `bytes weight = 4;` (minimal big-endian)
- `ConsensusPointProto`:
  - `bytes prevHash = 1;` (32B)
  - `bytes endHash = 2;` (32B)
  - `bytes totalWeight = 3;` (minimal big-endian)
  - `repeated ProducerDetailProto content = 4;`

---

### 3.2 Iterative RLP Wire Codec (P2P Subprotocol Framing)

Standard Ethereum RLP item framing (single byte `0x00..0x7f`; short string `0x80+len` for `0..55`; long string `0xb7+lenOfLen` for `>55`, rejecting non-canonical leading zero lengths or single-byte `<0x80` encoded as `0x81 xx`; short list `0xc0+len` for `0..55`; long list `0xf7+lenOfLen`).

#### Critical Zenon RLP Layout Rules (Do NOT Guess!)
1. **`HashHeight`**: 2-element list `[Hash(32B), Height(uint64)]`.
2. **`AccountHeader` (NESTED LIST QUIRK!)**: Because Go's `AccountHeader` embeds `HashHeight` as an anonymous struct field (`struct { Address Address; HashHeight }`), RLP does **not** flatten it:
   $$\operatorname{RLP}(\text{AccountHeader}) = \big[\, \text{Address}(20\text{B}),\; \big[\text{Hash}(32\text{B}),\; \text{Height}(\text{uint64})\big] \,\big]$$
   *(2-element outer list whose 2nd element is a 2-element inner list — **NOT** a flat 3-element list!)*
3. **`Nonce` (NESTED LIST QUIRK!)**: Because Go's `Nonce` is `struct { Data [8]byte }`, RLP encodes the struct as a 1-element list containing an 8-byte string:
   $$\operatorname{RLP}(\text{Nonce}) = \big[\, \text{Data}(8\text{B}) \,\big] = \texttt{0xc9 0x88} \mathbin{\|} \text{Data}[0..8] \quad (10\text{ bytes total})$$
4. **`AccountBlock.Amount`**: Minimal unsigned big-endian byte string (`0` $\mapsto$ `0x80`; leading zero bytes and `len > 32` rejected on wire decode, while full 32-byte values in $[0, 2^{256}-1]$ decode cleanly so the `< 2^{255}` `MaxAccountBlockAmount` bound is enforced as `ErrABAmountTooBig` by `verifier` rather than treated as an RLP framing error).
5. **`AccountBlock` (22-element list, Iterative Stack up to Depth `10,000`)**:
   `[Version, ChainIdentifier, BlockType, Hash, PreviousHash, Height, MomentumAcknowledged, Address, ToAddress, Amount, TokenStandard, FromBlockHash, DescendantBlocks, Data, FusedPlasma, Difficulty, Nonce, BasePlasma, TotalPlasma, ChangesHash, PublicKey, Signature]`.
6. **`Momentum` (11 to 13 elements, `rlp:"optional"` Trailing-Zero Trim)**:
   `[Version, ChainIdentifier, Hash, PreviousHash, Height, TimestampUnix, Data, Content, ChangesHash, PublicKey, Signature, NextFusionPrice?, NextWorkPrice?]`:
   - `NextFusionPrice == 0 && NextWorkPrice == 0` $\implies$ **11** elements (pre-DP v1 wire compatibility).
   - `NextFusionPrice != 0 && NextWorkPrice == 0` $\implies$ **12** elements.
   - `NextWorkPrice != 0` $\implies$ **13** elements.
   - Decoding accepts 11, 12, or 13 elements (missing optional elements default to `0`; `>13` or `<11` rejected).
7. **`DetailedMomentum`**: 2-element list `[Momentum, [AccountBlock, ...]]`.
   - **Genesis `BlocksMsg` Wire Rule**: When transmitting `BlocksMsg` (`0x16`), any `DetailedMomentum` with `Momentum.Height == 1` strips `Momentum.Content = []` and `AccountBlocks = []` on the wire!

---

### 3.3 Iterative JSON & Case-Insensitive Unmarshaling Rules (`internal/codec/jsonx`, `internal/nom/account_block_json.go`)

1. **Iterative `AccountBlock` JSON**: Must marshal/unmarshal `descendantBlocks` iteratively up to `MaxDescendantDepth = 10,000` without overflowing goroutine stacks, explicitly rejecting `null` elements inside `descendantBlocks`.
2. **Field Formats on `AccountBlock` JSON (`AccountBlockMarshal`)**:
   - `usedPlasma`: JSON key corresponding to `AccountBlock.TotalPlasma` (`uint64`).
   - `amount`: Base-10 ASCII decimal string (`"0"` when nil/zero). On unmarshal, **reject strings exceeding `MaxAmountDigits = 77` characters** (after optional leading `'-'`; an optional leading `'+'` counts toward the 77-character cap, before invoking integer parsing) to prevent CPU DoS!
   - `data`, `publicKey`, `signature`: Standard Base64 string matching Go `encoding/json` `[]byte` semantics: `nil` marshals as `null`, empty non-nil slice `[]byte{}` marshals as `""`, and non-empty slices marshal as Base64. Protobuf decoding leaves omitted/empty byte fields as `nil` (marshaling as `null`), whereas RLP decoding produces non-nil `[]byte{}` for empty `0x80` byte strings (marshaling as `""`). (RPC DTO wrappers in `internal/rpc` apply RPC-specific formatting independently.)
   - `nonce`: 16-char lowercase hex string (no `0x`); required on `AccountBlock.UnmarshalJSON` (missing or `null` `nonce` rejected).
   - `hash`, `previousHash`, `fromBlockHash`, `changesHash`: 64-char lowercase hex string (no `0x`).
   - `address`, `toAddress`: 40-char Bech32 `"z1..."`.
   - `tokenStandard`: 26-char Bech32 `"zts1..."` (`ZeroTokenStandard` = `"zts1qqqqqqqqqqqqqqqqtq587y"`).
   - **Extra RPC-only fields** (`ledger` API wraps blocks in `rpc.AccountBlock` adding `token`, `confirmationDetail`, `pairedAccountBlock` — see [08-NETWORK-SYNC-PILLAR-RPC-CLI.md](./08-NETWORK-SYNC-PILLAR-RPC-CLI.md)).
3. **Go `encoding/json` Compatibility Quirks**:
   - Case-insensitive struct key matching (exact match wins; otherwise first field in declaration order matching under ASCII case-folding).
   - Duplicate keys in the same JSON object: **last occurrence wins**.
   - Unknown object keys: silently ignored.

---

### 3.4 Zenon Binary ABI Specification (`internal/codec/abi`)

1. **Selector**: `SHA3-256("{Name}({t_0},{t_1},...)")[0..4]` (**FIPS-202 SHA3-256**, NOT Keccak-256!).
2. **Type Grammar**:
   - Rejects bare `"uint"` / `"int"`, mismatched brackets, **multi-dimensional brackets (`count('[') > 1`)**, zero sizes (`"uint0"`, `"bytes0"`, `"T[0]"`), `bytesN` with `N > 32`, `ArrayTy` sizes overflowing `MaxInt / elemSize`, and tuple heads overflowing `ErrHeadSizeOverflow`. `PackVariable` / `UnpackVariable` wrap decode failures with `abi.ErrInvalidVariableData` so corrupt persisted state is classified deterministically as a fatal `vmerr.InternalError` rather than a benign transaction revert.
   - Supported scalars: `uint8`, `uint16`, `uint32`, `uint64`, `uint256` (and any other `uintM`), `int8`, `int16`, `int32`, `int64`, `int256` (and any other `intM`), `bool`, `address` (20B), `tokenStandard` (10B), `hash` (32B), `bytes1..bytes32`, dynamic `bytes`, dynamic `string`, 1D slice `T[]`, 1D fixed array `T[N]`.
3. **32-Byte Word Alignment**:
   - **Left-padded (big-endian in bytes `32-L .. 32`)**: `uint*`, `int*` (two's complement mod $2^{256}$), `bool` (`0` or `1` in byte 31), **`address` (12 zero bytes + 20B)**, **`tokenStandard` (22 zero bytes + 10B)**.
   - **Right-padded (in bytes `0 .. N`)**: `hash` (32B), `bytes1..bytes32`, and data payloads of `bytes` / `string` (padded to $\lceil L/32 \rceil \cdot 32$).
4. **All 6 Non-Standard Zenon ABI Consensus Quirks (Mandatory!)**:
   - **Quirk 1 (`T[N]` of dynamic elements, e.g. `string[N]`, `bytes[N]`)**: `ArrayTy.requiresLengthPrefix()` is **`false`** (no outer offset word in tuple head!). `Pack` writes `N` 32-byte offsets starting at `32*N` followed inline by the `N` packed elements; `Unpack` resolves those offsets relative to **byte `0` of the root argument slice `output`** (`output[0:]`).
   - **Quirk 2 (`int256` unpacks unsigned!)**: Every `intM` / `uintM` outside `{8, 16, 32, 64}` (including `int256`) unpacks via unsigned `SetBytes(word[0..32])` $\in [0, 2^{256}-1]$.
   - **Quirk 3 (Strict `bool` vs. lax scalar padding on `Unpack`)**: `bool` requires `word[0..31] == 0 && word[31] \in {0, 1}` (`"abi: improperly encoded boolean value"` otherwise). All other scalar/fixed types (`uint8..64`, `int8..64`, `address`, `tokenStandard`, `bytesN`) ignore dirty padding bytes during `Unpack`!
   - **Quirk 4 (`GoString` arbitrary raw bytes)**: `string` carries arbitrary raw byte slices without UTF-8 validation or replacement during ABI `Unpack`/`Pack` and `len()` checks.
   - **Quirk 5 (Issue #269 Dynamic Aliasing Budget Guard)**: When unpacking `T[]` or `T[N]` of dynamic elements (`string`, `bytes`), maintain `decoded = 0` over the target buffer `buf` (`parentOutput[begin:]` for `T[]`, `output` for `T[N]`). Before unpacking element $j$ of byte length `length`, reject if `length > len(buf) - decoded`; otherwise `decoded += length`.
   - **Quirk 6 (PL-8 / PR #339 Repack & Trailing Bytes)**:
     - Post-`DynamicPlasmaSpork`, `CheckNoTrailingBytes` runs before `ValidateSendBlock`: unpacks `data[4:]`, re-packs `packed`, and if `len(packed) + 4 != len(data)` returns `ErrABDataTrailingBytes`.
     - Every `ValidateSendBlock` overwrites `block.Data` with canonical `ABI.PackMethod(...)`. For external blocks, `Supervisor` checks `block.ComputeHash() == preHash` after VM execution; any dirty scalar padding or pre-DP trailing bytes mutates `block.Data`, changing `ComputeHash()` and failing with `ErrABHashInvalid`!

---

## 4. Adversarially Verified Storage Key & `ChangesHash` Specification

> **CRITICAL WARNING**: Every key prefix, endianness (`BE_u64` vs `LE_u64`!), and integer encoding (`32B BigIntToBytes` vs `minimal BigInt.Bytes()`) in the `nom` database directly enters `Patch.Dump()` and therefore alters `AccountBlock.ChangesHash`, `Momentum.ChangesHash`, and `Momentum.Hash`! Every entry below has been verified directly against `go-zenon` source code.

### 4.1 `Patch.Dump()`, `KVReader.NewIter` Bounds & `ChangesHash` Exact Construction
0. **Universal `KVReader.NewIter(lower, upper)` Bound Invariant**: Across `pebble.Engine`, `pebble.Snapshot`, `FlatOverlay`, `MemEngine`, and `subStore`, `upper == nil` denotes no upper bound, whereas a **non-nil empty slice `upper == []byte{}` (`len(upper) == 0`)** denotes the empty half-open range `[lower, "")` and MUST return an immediately exhausted empty iterator (`Valid() == false`).
1. Each logical mutation in a `Patch` is serialized sequentially:
   - **`Put(k, v)`**: `[0x01] || uvarint(len(k)) || k || uvarint(len(v)) || v`
   - **`Delete(k)`**: `[0x00] || uvarint(len(k)) || k`
   where `uvarint` is standard unsigned 7-bit LEB128.
2. **`PatchHash(patch)`**: `SHA3-256(patch.Dump())` (empty patch $\mapsto$ `SHA3-256("")`).
3. **Exact Key Ordering & `SetFrontier` Boundary**:
   - **`AccountBlock.ChangesHash`**: Computed over the sorted ascending logical keys of `AccountStore` mutated during VM execution (**EXCLUDING** the account's 3 `SetFrontier` keys `[0x00]`, `[0x01 || hash]`, `[0x02 || be_u64(height)]`).
   - **Stored Account Pool Patch**: When `AccountPool` commits an `AccountBlockTransaction`, it appends the 3 `SetFrontier` `Put`s for each `DescendantBlock` (in slice order) and then for `tx.Block`.
   - **`Momentum.ChangesHash`**: When `MomentumVM` builds a momentum, it replays every confirmed block's stored `AccountPool` patch (which **INCLUDES** each account's `[0x00]`, `[0x01..]`, `[0x02..]` writes!) under `[0x03] || addr[20] || acctKey`, plus momentum-level writes (`[0x04..]`, `[0x05..]`, `[0x08..]`, `[0x09..]`), sorts **all** mutated `MomentumStore` keys in **strict ascending lexicographical byte order**, and hashes `Patch.Dump()` (**EXCLUDING** the momentum's *own* top-level `[0x00]`, `[0x01..]`, `[0x02..]` `SetFrontier` keys, which `VersionedStore.Add` appends afterwards!).

### 4.2 Master Key-Prefix & Value-Encoding Table

| Database | Key Layout | Exact Value Encoding | Notes |
|---|---|---|---|
| **`nom` Physical Top-Level** | `[0x55] \|\| logicalKey` | Logical value (`Delete` removes key in Pebble!) | `frontierByte = 0x55` (`85`) |
| | `[0x66] \|\| be_u64(momHeight)` | `Patch.Dump()` (including momentum `SetFrontier`) | `patchByte = 0x66` (`102`) |
| | `[0x77] \|\| be_u64(momHeight)` | Inverse `RollbackPatch.Dump()` | `rollbackByte = 0x77` (`119`) |
| | `[0x6d] \|\| metaKey` | Raw metadata bytes | `metadataByte = 0x6d` (`'m'`). Reserved internal keys: `[0x6d, 0x00, 'f']` (`finalizedHeight` `be_u64`), `[0x6d, 0x00, 'h']` (`logicalFrontier` `HashHeightProto`); application metadata (`metaKey[0] != 0x00`): `"genesis-spork-address"` $\to$ `addr[20]` (bound before height-1 commit and verified fail-closed via `ErrMissingGenesisSporkAddress` / `ErrSporkAddressMismatch` on reopen), `"node:plasma_profile"` $\to$ UTF-8 profile name. |
| **Store Version Keys** (both `MomentumStore` & `AccountStore`) | `[0x00]` | `HashHeightProto` | `frontierIdentifierKey` |
| | `[0x01] \|\| hash[32]` | `be_u64(height)` (8B) | `heightByHashPrefix` |
| | `[0x02] \|\| be_u64(height)` | `MomentumProto` or `AccountBlockProto` | `entryByHeightPrefix` |
| **`MomentumStore` Logical Keys** (**enters `Momentum.ChangesHash`!**) | `[0x03] \|\| addr[20] \|\| acctKey` | `AccountStore` value | Confirmed account state |
| | `[0x04] \|\| addr[20] \|\| mboxKey` | `AccountMailbox` value | Confirmed mailbox state |
| | `[0x05] \|\| blockHash[32]` | `be_u64(momHeight)` (8B) | `blockConfirmationHeightPrefix` |
| | `[0x08] \|\| addr[20]` | **`BigIntToBytes(znnBalance)` (32B BE left-padded; 32 zero bytes when `0`!)** | Cached ZNN balance (**MUST be 32B padded!**) |
| | `[0x09] \|\| blockHash[32]` | `AccountHeaderProto` | `accountHeaderByHashPrefix` |
| **`AccountStore` Logical Keys** (**enters `AccountBlock.ChangesHash`!**) | `[0x03] \|\| zts[10]` | **`BigIntToBytes(balance)` (32B BE left-padded; 32 zero bytes when `0`, never deleted!)** | Token balance |
| | `[0x04] \|\| contractKey` | ABI-packed variable bytes (or `Delete`) | Embedded contract KV storage *(Note: `Common` reward keys use prefixes `0x80..0x88` inside `contractKey`, with `le_u64(epoch)` on `0x84` and `Pillar` `0x05`, vs `be_u64(epoch)` on `Pillar` `0x06` — see [06-EMBEDDED-CONTRACTS-CORE.md](./06-EMBEDDED-CONTRACTS-CORE.md)!)* |
| | `[0x05]` | **`BigIntToBytes(chainPlasma)` (32B BE left-padded!)** | Cumulative `FusedPlasma` spent |
| | `[0x06] \|\| sendHash[32]` | `be_u64(1)` (8B: `[0,0,0,0,0,0,0,1]`) | `receivedBlockPrefix` (`MarkAsReceived`) |
| | `[0x07]` | `be_u64(seqCursor)` (8B) | Embedded `sequencerLastReceivedKey` |
| **`AccountMailbox` Logical Keys** (**enters `Momentum.ChangesHash`!**) | `[0x04] \|\| sendHash[32]` | **`be_u64(1)` (8B: `[0,0,0,0,0,0,0,1]`)** | `unreceivedBlockPrefix` (permanent all-sends index; **8 bytes, NOT 1 byte!**) |
| | `[0x05] \|\| sendHash[32]` | **`be_u64(1)` (8B)** on send; **`Delete`** on receive | `pendingBlockPrefix` (currently unreceived sends) |
| | `[0x06] \|\| sendHash[32]` | `AccountHeaderProto` (of receiving block) | `blockWhichReceives` (in **sender's** mailbox!) |
| | `[0x07]` | `be_u64(numInserted)` (8B) | Embedded FIFO `sequencerNumInsertedKey` |
| | `[0x08] \|\| be_u64(seqIdx)` | `AccountHeaderProto` (of send block) | Embedded FIFO `sequencerHeaderByHeightPrefix` |
| **`consensus` DB** | `[0x00] \|\| be_u64(periodTick)` | `ConsensusPointProto` | `PrefixPeriodPoint = 0x00` (300s tick) |
| | `[0x01] \|\| be_u64(epochTick)` | `ConsensusPointProto` | `PrefixEpochPoint = 0x01` (86,400s epoch) |
| | `[0x0a] \|\| proofMomHash[32]` | `ElectionDataProto` | `PrefixElectionResult = 0x0a` (`10`) |
| **`cache` DB** (`rollbackCacheSize = 100`, `PreserveEmptyValues = true`) | `[0x55]` / `[0x77] \|\| be_u64(h)` | Frontier (`0x01 \|\| payload` presence tag so live `[]` vs physical `Delete` is unambiguous) & last `100` rollback patches | Physical versioned wrapper |
| | `[0x03, 0x00] \|\| addr[20] \|\| be_u64(h)` | `ToMinimalBytes(beneficiaryFusedQsr)` (`[]` when `0`) | Beneficiary fused QSR at momentum height `h` |
| | `[0x03, 0x01] \|\| addr[20] \|\| be_u64(h)` | `ToMinimalBytes(chainPlasma)` (`[]` when `0`) | Account cumulative `ChainPlasma` at height `h` |
| | `[0x04, 0x00] \|\| sporkId[32] \|\| be_u64(h)` | ABI-packed `Spork` variable bytes (`[]` if deleted) | Spork state written at momentum height `h` |
