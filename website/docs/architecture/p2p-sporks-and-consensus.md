---
id: p2p-sporks-and-consensus
title: P2P, Sporks & Consensus Seam
description: Dual-stack Legacy DevP2P and libp2p networking with atomic transport switching, all 8 Alphanet protocol spork gates, and the ConsensusEngine seam.
sidebar_position: 4
---

# P2P Transports, Spork Ladder & Consensus Seam

## Dual-Transport P2P Stack (`internal/p2p`)

`go-zenon-v1` supports both legacy DevP2P and modern libp2p behind a unified `SwitcherServer`, speaking the canonical `"eth"/61` wire protocol (`0x10..0x18`):

| Transport | Stack | Capabilities |
|---|---|---|
| **Legacy DevP2P** (`internal/p2p/legacy`) | Discovery v4 + pre-EIP-8 RLPx | Genesis/pre-spork peering, `maxPeers = 60`, `maxPending = 10`, `16` active dials, `64` inbound bonds |
| **Modern libp2p** (`internal/p2p/libp2p`) | `/znn/eth/1` + `/znn/eth/1/tiebreak` + Kademlia DHT `/znn/kad/1.0.0` | `maxPeers = 60`, `reservedOut = 16`, `maxInPerOrigin = 11`, `peerDB <= 2,000` records, Noise + Yamux, `500ms` Identify wait + `5s` antisymmetric `NodeID` simultaneous-dial tie-breaker |
| **Live Switcher** (`internal/p2p/switcher`) | `SwitcherServer` | Polls `SporkIndex` every `1s`; when `Libp2pSpork` activates, stops legacy DevP2P outside `mu`, migrates peers, and binds libp2p on port `35995` cleanly without restarting the node |

### Peer Quarantine & Wire Hardening (`internal/protocol`)

- Enforces strict per-peer lookup (`8,192/s`) and reply (`16 MiB/s`) token buckets and `1,024`-message / `16 MiB` broadcast queues.
- Immediately rejects and disconnects/quarantines peers serving, on request, invalid Ed25519 pubkey lengths (PR #350), tampered `ChangesHash`, invalid side-chains (PR #83/#175/#244), oversized `GetBlocksMsg` (PR #84/#129), or corrupted protobuf frames (PR #141/#154).
- Rejects an invalid momentum that arrives as unsolicited gossip without penalizing the peer that relayed it: `go-zenon` up to `v0.0.10` forwards momentums before validating them, so the sender is usually an honest relay. Such a message only shows that the peer holds the momentum's parent.
- Sends legacy DevP2P peers the hash announcement of a new momentum as well as the momentum itself: `go-zenon` `v0.0.10` ignores a full momentum while it is not synced (a peer advertises a height above its own, or it has too few peers), but acts on an announcement regardless. A node that is importing the momentum when the announcement arrives downloads it again only if that import fails.
- Supports clean canonical rollbacks and competing-fork reorgs up to the `30`-block reorg window (`ChainCache` retains `100` heights of undo history), bracketing speculative side-chain imports with tentative finality (`BeginTentativeImport`/`EndTentativeImport`) and retaining any valid imported prefix that strictly surpasses the old frontier.
- Coalesces post-`DynamicPlasmaSpork` outbound `TxMsg` gossip in `25ms` / `64`-block / `512 KiB` frames and scales uncommitted user-block re-broadcasting with `MaxBasePlasmaInMomentum`.

## All 8 Implemented Sporks

| Spork | Behavior Enabled at `EnforcementHeight` |
|---|---|
| `AcceleratorSpork` | Enables Accelerator-Z project/phase funding and Pillar voting |
| `HtlcSpork` | Enables SHA3-256 & SHA-256 Hash Time-Locked Contracts |
| `BridgeAndLiquiditySpork` | Enables Bridge (20 methods) and Liquidity (15 methods) embedded contracts |
| `Libp2pSpork` | Triggers live DevP2P → libp2p transport cutover on port `35995` |
| `DynamicPlasmaSpork` | Transitions `Momentum` `v1 → v2` (`NextFusionPrice`, `NextWorkPrice`), S-7 acknowledgment recency, PR #179 receive-with-data refusal, PR #339 canonical ABI re-pack, and `0.0.11` consensus hardening (`Uint256` overflow/underflow checks per PR #359, `Bridge.Redeem`/`RemoveTokenPair`/`TimeChallenge`, `PTLC` BIP-340 `mod n`, `Pillar` `RegisterLegacy`/zero-backer refund) |
| `PTLCSpork` | Enables Point Time-Locked Contracts (Ed25519, BIP-340 Schnorr, secp256k1, PR #216 `ReclaimLock`) |
| `EmbeddedRefundSpork` | Enables deterministic refunds of failed embedded contract calls |
| `EpochRewardTermsSpork` | Activates updated Pillar epoch reward-share term rules |

:::info Unknown Spork Fail-Stop (`spec/02 §7`)
If an activated spork unknown to this binary reaches `EnforcementHeight`, `MomentumPool` returns `ErrUnknownActiveSpork` and `Node` initiates a clean fail-stop (`exit code 2`) without persisting or advancing onto the unimplemented height.
:::

## Pluggable Consensus Seam (Narwhal & Tusk Ready)

`internal/consensus` decouples `LegacyDposV1` (`GoRandV1` with all 607 `RNG_COOKED` constants, `ElectionStore`, `PointStore`, `DelegationIndex`) behind explicit interfaces (`ConsensusEngine`, `ConsensusSwitcher`, `FinalityWatermark`):

- Today, `ConsensusSwitcher` runs `LegacyDposV1` with 100% bit-for-bit Alphanet election & producer-slot parity.
- At a future spork height, a DAG-based mempool + asynchronous BFT ordering engine (such as **Narwhal & Tusk**) can activate cleanly behind `ConsensusSwitcher`, synthesizing canonical `DetailedMomentum` commits without modifying the VM, embedded contracts, Pebble storage engine, or JSON-RPC layer.
