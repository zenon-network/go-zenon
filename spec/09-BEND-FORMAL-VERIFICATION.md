# 09 — Formal Verification in Bend 2.0.40 & Phase-by-Phase Bend Law Gates

`go-zenon-v1` elevates formal verification from an end-of-project check into a **first-class per-phase exit gate**. Every build phase (`Phase 0` through `Phase 7`) ships with its own pure **Bend 2.0.40** model, machine-checked universal `law` theorems (`--check-only` + Lean 4.34.0 `--verdict`), witnessed model mutants (`witness.bend`), Go differential trace comparisons (`//go:build bendrules`), `go test -overlay` fault-injection checks, and bounded exhaustive sequence checks—preserving 100% of the protocol guarantees of `go-zenon` and `zenon-rs` (**163 consolidated universal laws**, **196 witnessed mutants**, and **48 Go `-overlay` faults**) while adding formal laws for **every single subsystem and new architectural speedup** (`FlatOverlay`, `DelegationIndex`, `SyncReorg`, `ContentSelector`, `Bridge/Swap`, and `Arith/ABI`).

Nothing under `test/bend/` or behind `//go:build bendrules` is ever compiled into production `znnd` or `libznn` binaries.

---

## 1. Bend 2.0.40 + Lean 4.34.0 Verification Architecture

### 1.1 Why Two Halves Are Mandatory
Bend proves mathematical theorems universally ($\forall$ Peano `Nat` inputs, unbounded) about a pure Bend model, while `znnd` executes Go code. Therefore every rule suite consists of **six mandatory verification steps** (`test/bend/run.sh`):

| Step | Command / Mechanism | Pass Criterion | What It Guarantees |
|---|---|---|---|
| **0. Version Pin** | `bend version` (native `~/.bend/bin/bend` or SHA-256-pinned Docker `go-zenon-bend:2.0.40`) | Exact match `bend 2.0.40` (both in Step 1/3 env and Step 2 `$VIMAGE`) | Eliminates silent prover drift. |
| **1. Proofs** | `bend <suite>/PROOF.bend --check-only` (`--network none`, `:ro` mount) | Exit `0` and stdout matches `^ALL PROOFS CHECK` | Every `law` in `LAWS.bend` is proven constructively with terminating structural recursion (zero `@unsafe`, zero `?TODO`). |
| **2. Verdict** | `bend <suite>/PROOF.bend --verdict` inside `go-zenon-bend:2.0.40-verdict` (Lean `4.34.0`) | Exit `0` and stdout matches `^ALL PROOFS CHECK` | Re-verifies every proof term inside Bend's minimal `BendTT` kernel whose soundness is formally proven in Lean 4.34.0. |
| **3. Witnessed Mutants** | `mutants.py --apply` + `--check-only` + `witness.bend` + `mutants.py --judge` | **100% of listed mutants `caught`**: proofs fail (`SOME PROOFS FAIL`) **AND** `witness.bend` flips from `True` on the model to `False` on the mutant | Proves laws are not vacuous and proofs didn't merely break syntactically on a text diff. |
| **4. Go Differential Trace** | `go test -tags bendrules -count=1 -v -run <SuiteRegex> ./test/bend/...` | Exit `0` with `TestBend<Suite>` executed (`BEND_RANDOM=40` default), zero `bend-diff:` / `bend-check:` / `bend-unreadable:` lines against `<suite>/trace.bend`, and no `no tests to run` warning | Verifies the real Go implementation matches the proven Bend model trace-for-trace. |
| **5. Node Fault Injection** | `node_faults.py` generating transient mutated Go files in `.scratch/` via `go test -overlay` (`BEND_RANDOM=0`, production files untouched) | **100% of node faults `caught`** with exact expected `(scenario, node_line, model_line)` `bend-diff:` + `bend-check:` lines (`?` unreadable lines = `ERROR`) | Proves Step 4 actually detects real Go bugs in the verifier, VM, storage, consensus, and sync layers. |
| **6. Sharded Exhaustive** | `DEPTH=1..4 SHARDS=N` (`DEPTH=0` default skips) enumerating **every** sequence of length `1..D` over each rule's step alphabet | `different=0` and deterministic per-shard SHA-256 sequence-name digest matches `summary.py` | Zero sampling blind spots up to length `DEPTH`. |

### 1.2 Bend 2.0.40 Language & Proof Discipline
1. **Strict Structural Termination**: Put the shrinking `Nat` / `List` parameter **first** in recursive definitions; never use `@unsafe`, mutual recursion, or `?TODO`.
2. **Affine & `+` Quantities**: Types used in state/laws are `is Data`; mark multi-use bindings `+x` (or run `test/bend/plus.py`).
3. **Computed Scrutinees**: Bend `match` inspects parameters/pattern variables only—pass computed expressions (`f(x)`) into a helper `def go(res: ...)` to pattern-match.
4. **Arithmetic & Division**: Build all division, floor/ceiling (`FloorDiv` vs `TruncDiv`), and modular remainder proofs on top of a shared proven Peano arithmetic library (`test/bend/common/arith.bend`), never assuming unproved arithmetic axioms.
5. **Executable Bound vs. Universal Proof**: `trace.bend` and `witness.bend` run on concrete numbers $< 2^{48}$ (Bend runtime `U48`/Peano evaluator limit), whereas `PROOF.bend` proves every `law` universally over unbounded `Nat` (`0 .. ∞`, covering Zenon's full $2^{255}-1$ range).

---

## 2. Phase-by-Phase Bend Law Suites (Enabling Modular Work-Package Execution!)

In legacy `go-zenon`, `test/bend/` could only run Steps 4–6 after the *entire* node (`zenon/mock`) existed. In `go-zenon-v1`, **each of the 8 Build Phases has its own self-contained Bend suite whose Step 4–6 differential harness runs directly against that Phase's Go layer (`L0`..`L9`)**, so every work package is formally verified **before** moving up the stack!

| Build Phase | Bend Suite Directory | Laws | Witnessed Mutants | Node Faults (`-overlay`) | Layer Tested in Steps 4–6 |
|---|---|---|---|---|---|
| **Phase 0**: Foundation, `Uint256` & Hand-Rolled Crypto/Codecs | `test/bend/arith_abi/` | **15** | **12** | **4** | `L0`–`L2` (`common`, `crypto`, `codec`) |
| **Phase 1**: Multi-Threaded Pebble Storage, `FlatOverlay` & Cache | `test/bend/storage_overlay/` | **14** | **16** | **5** | `L1`, `L4` (`storage`, `chain/cache`) |
| **Phase 2**: PoW, Dynamic Plasma, Chain, Mailbox & Pools | `test/bend/plasma/` (**24**) + `test/bend/pool_recency/` (**8**) | **32** | **47** (`35 + 12`) | **7** | `L3`–`L4`, `L7` (`pow`, `chain`, `genesis`) |
| **Phase 3**: Consensus, `GoRandV1`, `DelegationIndex` & Narwhal Seam | `test/bend/elections_index/` | **13** | **14** | **4** | `L4`–`L5` (`chain` `DelegationIndex`, `consensus`) |
| **Phase 4**: Verifier, VM Lifecycle & Core Embedded Contracts | `test/bend/ledger/` (**17**) + `test/bend/rewards/` (**29**) | **46** | **56** (`24 + 32`) | **10** | `L6` (`vm`, `verifier`, Core Contracts) |
| **Phase 5**: Extended Contracts (`Accelerator`, `Swap`, `HTLC`, `PTLC`, `Bridge`, `Liquidity`) | `test/bend/escrow/` (**18**) + `test/bend/bridge_swap/` (**16**) | **34** | **35** (`17 + 18`) | **11** | `L6` (`vm`, Extended Contracts) |
| **Phase 6**: P2P Transports, Switcher & 4-Stage Sync/Reorg Pipeline | `test/bend/sync_reorg/` | **5** | **9** | **4** | `L2`, `L7` (`p2p`, `protocol`) |
| **Phase 7**: Pillar `ContentSelector`, JSON-RPC, CLI/FFI & Full Node | `test/bend/selector_rpc/` + full `./test/bend/` | **4** | **7** | **3** | `L8`–`L9` (`pillar`, `rpc`, `node`) |
| **Grand Total Across All 8 Phases** | **11 Suites (`WITNESSED`)** | **163 Laws** | **196 Mutants** | **48 Faults** | **Layers `L0` $\to$ `L9` End-to-End** |

---

## 3. Detailed Specification of Every Phase's Bend Laws, Mutants & Faults

### 3.1 Phase 0 Suite — `test/bend/arith_abi/` (15 Laws, 12 Mutants, 4 Go Faults)
Formally verifies the arithmetic, bit-conversion, and ABI invariants that underpin every higher layer (complemented by full-256-bit `math/big` Go property tests in `internal/common/uint256_test.go`):
- **Core Laws (`LAWS.bend`)**:
  1. `divmod_euclid_exact`, `trunc_vs_floor_negative_exact`: Proves $\forall a > 0, b > 0$: when $b \nmid a$, $\operatorname{FloorDiv}(-a, b) = \operatorname{TruncDiv}(-a, b) - 1$, and when $b \mid a$, $\operatorname{FloorDiv}(-a, b) == \operatorname{TruncDiv}(-a, b)$.
  2. `u256_add_overflow_and_cancel`, `u256_underflow_detected`, `u256_mul_exact_and_overflow`: Proves multi-limb carry/borrow exactness, add/sub cancellation, and high-limb multiplication overflow detection.
  3. `bytes32_roundtrip_canonical`, `minimal_bytes_canonical`: Proves `ToBytes32` vs `ToMinimalBytes` round-trip, canonical no-leading-zero uniqueness, and `ToMinimalBytes(0) == []`.
  4. `bech32_convert_bits_5_8_roundtrip`, `bech32_pad_true_extra_group_lengthens`: Proves 20-byte (`32×5b`) and 10-byte (`16×5b`) payloads round-trip losslessly and any extra 5-bit group changes output byte length under `pad=true`.
  5. `abi_dynamic_elements_aliasing_guard`, `abi_repack_idempotent`, `abi_trailing_bytes_detected`, `abi_strict_bool_refuses_dirty_pad`, `abi_array_dynamic_no_outer_offset`, `amount_decimal_cap_enforced`: Proves Issue #269 dynamic byte-budget iff guard (`decoded + length <= len(buf)`), PL-8 canonical repack idempotence (`Pack(Unpack(Pack(x))) == Pack(x)`), trailing-byte detection, strict boolean padding, Zenon's inline `T[N]` dynamic offset rule, and `MaxAmountDigits = 77`.
- **Witnessed Mutants (12)**: `floor-uses-trunc`, `limb-carry-dropped`, `sub-borrow-dropped`, `zero-minimal-writes-0x00`, `bech32-pad-false`, `abi-aliasing-budget-skipped`, `abi-aliasing-resets-decoded`, `abi-bool-ignores-high-bytes`, `abi-trailing-bytes-ignored`, `abi-dynamic-array-adds-head-offset`, `u256-mul-high-limb-dropped`, `amount-78-digits-accepted`.
- **Go `-overlay` Faults (4)**: Drop carry in `Uint256.Add`; replace `FloorDiv` with `TruncDiv`; disable `forEachUnpack` `decoded` budget check; skip `readBool` upper-31-byte zero check.

---

### 3.2 Phase 1 Suite — `test/bend/storage_overlay/` (14 Laws, 16 Mutants, 5 Go Faults)
Formally proves that `go-zenon-v1`'s high-speed **`FlatOverlay` + Undo Log + Native Frontier `Delete` + `ChainCache` Pruning** is 100% observationally and hash-equivalent to `go-zenon`'s 5-layer `MemDB` reference model:
- **Core Laws (`LAWS.bend`)**:
  1. `overlay_refines_reference_map`: Universal refinement over arbitrary `OvOp` sequences proving exact lookup semantics over `(Overlay, HotCache, BaseSnapshot)` plus nonexistent-delete preservation.
  2. `overlay_transactions_exact`: Universal transactional refinement over arbitrary `TxOp` (`Put`, `Del`, `Save`, `Reset`, `Done`) sequences matching a snapshot-stack reference model—including nested checkpoints, reset without save, and pre-Save `SequencerPopFront` survival.
  3. `changes_canonical_sorted_dedup`, `changes_excludes_own_set_frontier`, `momentum_changes_includes_account_set_frontier`: Proves `FlatOverlay.Changes()` produces the **exact same sorted, deduplicated `Patch`** as a skip-list `MemDB` regardless of insertion/deletion order.
  4. `rollback_patch_left_inverse`, `pop_n_restores_ancestor_and_cleans_patches`, `native_delete_matches_empty_tombstone`, `hot_cache_coherent_after_add_and_pop`, `finality_watermark_forbids_deep_pop`, `coalesced_commit_equals_sequential_add`: Proves $\forall S, P$: $\operatorname{Apply}(\operatorname{Rollback}(S, P), \operatorname{Apply}(P, S)) \equiv S$ across native `pebbleBatch.Delete`, exact multi-height `Pop(N)` restoration + patch cleanup, `FinalityWatermark` monotonicity (LUP-210 #83), and replay determinism of coalesced `BatchCommitter`.
  5. `cache_find_value_at_height_exact`, `cache_delete_writes_zero_marker_not_tombstone`, `cache_prune_preserves_queries`: Proves `ChainCache` height-versioned reads and `pruneAccountCache` baseline/beneficiary preservation.
- **Witnessed Mutants (16)**: `delete-falls-through-to-base`, `reset-wipes-pre-save-writes`, `done-discards-writes`, `changes-unsorted`, `rollback-restores-post-value`, `rollback-misses-prior-value-on-overwrite`, `native-delete-skips-rollback-entry`, `cache-delete-removes-height-marker`, `cache-prune-deletes-baseline`, `cache-find-returns-higher-height`, `set-frontier-included-in-block-hash`, `account-set-frontier-dropped-in-mom`, `overwrite-same-key-duplicates-patch`, `delete-nonexistent-corrupts-base`, `pop-leaves-patch-entry`, `hot-cache-serves-stale-after-pop`.
- **Go `-overlay` Faults (5)**: Skip `Deleted` tombstone flag in `FlatOverlay.Get`; off-by-one `keys[:len]` in `pruneAccountCache`; omit `0x00`-marker in `cacheExtractor.Delete`; rewind `undoLog` to `0` instead of `checkpoint` on `Reset()`; omit sorting in `FlatOverlay.Changes()`.

---

### 3.3 Phase 2 Suites — `test/bend/plasma/` (24 Laws, 35 Mutants) + `test/bend/pool_recency/` (8 Laws, 12 Mutants)
1. **`test/bend/plasma/` (24 Laws, 35 Mutants)**: Full verification of QSR fusion conservation (`fuse_conserves_total_qsr`, `cancel_fuse_conserves_total_qsr`), iff preconditions (`fuse_preconditions_iff_and_effects`, `cancel_fuse_preconditions_iff_and_refund`), `MaxFusionPlasmaForAccount` caps, `submit_plasma_cap_iff`, `stateless_confirm_independent_of_pending`, `tick_promotes_only_confirmed_pending`, `release_used_only_for_confirmed`, PR #346 unsigned PoW characterization + legacy signed target formula (`pow_legacy_signed_target_spec`), `compute_base_plasma_spec` conservation & floor bounds, `valid_price_monotone` & `higher_price_strict_order`, Euclidean `NextResourcePrice` bounds/direction/exact step-down formula (`dp-step-down-uses-quo` caught!), and `spork_activation_iff_and_delay` / `spork_activation_irreversible`.
2. **`test/bend/pool_recency/` (8 Laws, 12 Mutants)**:
   - **Mailbox & FIFO Sequencer Laws**: `sequencer_fifo_spec`, `mailbox_send_receive_bookkeeping`.
   - **Acknowledgement Recency Laws (Issue #227)**: `recency_check_iff_spec` (unified iff characterization of pre-DP, embedded exemption, parent pass, canonical check, and enforced-spork lower bound), `recency_evicts_failing_block_and_descendants`.
   - **`AccountPool` Laws**: `pool_priority_order_and_tiebreak` (smaller hash wins uncommitted fork tie!), `pool_embedded_changes_hash_immutable`, `force_add_replaces_unequal_bytes_and_replays_higher`, `pool_fork_higher_ratio_replaces_and_truncates_higher`. *(Genesis conservation and `MaxUncommittedBlocksPerAccount=500` constant checks are verified in `internal/genesis/genesis_test.go` and `internal/chain/pools_test.go`.)*

---

### 3.4 Phase 3 Suite — `test/bend/elections_index/` (13 Laws, 14 Mutants, 4 Go Faults)
Formally proves both Legacy DPoS v1 elections/points **and** `go-zenon-v1`'s $O(1)$ incremental `DelegationIndex`:
- **Core Laws (`LAWS.bend`)**:
  1. `delegation_index_matches_full_scan` + `full_scan_delegation_spec_sanity` + deepened `delegation_index_rollback_restores_exact_weights`: **Master Equivalence Theorem** across arbitrary ZNN transfers, `Register`, `Revoke`, `Delegate`/`Undelegate`, commits, and arbitrary multi-op rollbacks, plus direct `apply_op` transition postconditions for `OpRegister`, `OpRevoke`, `OpDelegate`, and `OpTransferZnn`!
  2. `sort_pd_by_weight_spec`: Strict total ordering `(Weight DESC, Name ASC)` (irreflexivity, asymmetry, transitivity, connexity/totality, unequal-weight descending direction, equal-weight ascending tie-break) plus length preservation and sortedness.
  3. `select_producers_spec`: Unified spec covering empty refusal, exact `node_count`, partition-length preservation, non-resorted groupB tail append, unselected `groupA` member inclusion in `groupB` for all indices in `perm_a`, and small-set clean repetition.
  4. `proof_time_tick_0_1_uses_genesis_plus_1`, `momentum_before_time_strictly_less` ($M.\text{Timestamp} < t$), `slot_timestamp_must_be_on_grid`.
  5. `period_point_hash_chain_contiguous`, `compound_point_left_append_associative`, `compound_point_unfinished_not_cached_to_db`, `compound_point_trunc_averages_weights`, `reorg_invalidates_mismatched_end_hash` (including the parameterized `effective_max_reorg(max_reorg, frontier, finalized) = min(max_reorg, frontier - finalized)` finality-watermark clamp).
- **Witnessed Mutants (14)**: `index-forgets-old-pillar-on-redelegate`, `index-keeps-revoked-pillar-weight`, `index-misses-receiver-znn-credit`, `index-drifts-on-rollback`, `momentum-before-time-allows-equal`, `tick-1-uses-tick-formula`, `unselected-top15-dropped-from-groupB`, `groupB-resorted-after-append`, `compound-caches-unfinished-epoch`, `compound-divides-by-288-when-partial`, `reorg-keeps-stale-period-point`, `sort-pd-tiebreak-descending-name`, `pillar-own-stake-counted-without-delegation`, `off-grid-timestamp-accepted`.

---

### 3.5 Phase 4 Suites — `test/bend/ledger/` (17 Laws, 24 Mutants) + `test/bend/rewards/` (29 Laws, 32 Mutants)
- **`ledger` (17 Laws, 24 Mutants)**: Proves deepened `no_value_created` (covering normal ledger steps, embedded deposit/refund/rollback paths, and composing with receive admission), `overspend_refused`, `send_debits_and_enqueues_unconfirmed`, `account_chain_strict_height_contiguity`, `receive_admission_iff` (unified soundness core covering send existence, confirmation, receive-once, and Mainnet `10,109,240` height gate), `momentum_only_confirms`, `receive_credits_addressee_and_advances_height`, `account_heights_monotone`, `EmbeddedRefundSpork` pre/post-spork behaviors, `recovery_bsearch_spec`, `token_burn_recovery_ma_accepts_only_earliest_for_pre_spork_embedded_burn`, plus **3 added consensus guarantees**: `hardening_off_equals_legacy_step` (universal pre-spork parity with frozen v0.0.10 across 7 spork-gated rules), `verify_accept_implies_invariants` (composed block verifier soundness, backed by Go property test `TestVerifierAcceptedBlocksPreserveInvariants` in `internal/vm/supervisor/verifier_soundness_property_test.go`), and `token_burn_no_underflow` (PR #359 guard).
- **`rewards` (29 Laws, 32 Mutants)**: Proves deepened ZNN & QSR emission schedules (including inductive cumulative emission bounds), parametric `pool_shares_conserve_budget` and `pro_rata_distribution_conserves_pools` (instantiating shared `Arith.share_distribution_conserves_pool` from `test/bend/common/arith.bend`), `delegation_weights_bounded_by_supply`, deepened `epoch_snapshot_isolated_across_live_ops` (arbitrary live delegation ops), `terms_unsettled_epochs_preserved` & `terms_update_effective_next_epoch_spec`, Pillar two-pool split + zero-backer fallback, `sentinel_uptime_eligible_iff` (`10*uptime > 9*duration && end > start`), `stake_weight_monotone_in_months_and_amount`, `update_epoch_cap_and_monotonicity`, `collect_reward_claim_once_and_empty_refused`, `reward_ledger_isolation_and_conservation`, and `uint256_overflow_rejected_in_reward_credit` (PR #359 guard). *(Single-point share/boundary vectors are verified in `internal/vm/abi_common/rewards_vectors_test.go`, `internal/vm/contracts/pillar/pillar_test.go`, and `internal/vm/contracts/stake/stake_test.go`.)*

---

### 3.6 Phase 5 Suites — `test/bend/escrow/` (18 Laws, 17 Mutants) + `test/bend/bridge_swap/` (16 Laws, 18 Mutants)
1. **`escrow` (18 Laws, 17 Mutants)**: Proves deepened multi-step `vault_keeps_value`, deepened `windows_do_not_overlap` (window disjointness/exhaustiveness + out-of-window contract operation refusal across all 4 contracts), `failed_call_or_descendant_rolls_back_all`, **`descendant_depth_bounded_rollback`** (bounded execution matching `MaxDescendantDepth` in `internal/vm/supervisor/vm.go`), `only_the_maker_reclaims`, unified 6→1 `escrow_entry_consumed_at_most_once`, and all HTLC, PTLC, and Stake soundness & spork-gated laws.
2. **`bridge_swap` (16 Laws, 18 Mutants)**:
   - **Swap & Bridge Conservation**: `swap_claim_once`, `swap_decay_spec`, `bridge_wrap_unwrap_redeem_conservation`, `unwrap_txhash_logindex_unique`, `redeem_guard_and_once_only`, **`bridge_redeem_requires_pair_match_and_redeemable`** (post-`DynamicPlasmaSpork` hardening guard).
   - **Halt, TimeChallenge & Guardians**: `halt_blocks_actions_including_unhalt_cooldown`, `bridge_can_perform_action_requires_min_guardians`, `time_challenge_spec`, **`time_challenge_comparison_overflow_safe`** (post-`DynamicPlasmaSpork` overflow-safe subtraction vs u64 wrap), `guardian_emergency_strict_majority`.
   - **Liquidity**: `liquidity_tuple_10000_bps_exact_post_dp` (defeating uint32 wrap post-DP), `liquidity_stake_linear_weight_1x_to_12x` (distinct linear `m*amt` formula), `liquidity_reward_distribution_conserves_pool` (via shared `Arith.share_distribution_conserves_pool`), `legacy_liquidity_11th_epoch_skip_preserved`, `post_spork_liquidity_update_caps_at_1_epoch`.

---

### 3.7 Phase 6 Suite — `test/bend/sync_reorg/` (5 Laws, 9 Mutants, 4 Go Faults)
Formally proves parallel pre-verification equivalence, reorg safety, and peer penalty attribution *(while operational DoS/network policy rules — `RequestBudget`, `PeerDB` two-tier eviction, and broadcast fanout — are verified in Go tests under `internal/protocol/` and `internal/p2p/libp2p/` and Go `-overlay` faults)*:
- **Core Laws (`LAWS.bend`)**:
  1. `parallel_preverify_matches_serial`, `parallel_error_precedence_context_before_crypto`: Proves Stage-2 parallel worker verdicts + Stage-4 sequential state verification match serial verification with identical error precedence.
  2. `reorg_import_iff_spec`, `reorg_failed_side_batch_restores_canonical_and_mempool`: Complete iff spec of 30-block / finality-watermark / strict `>` longest-chain reorg, atomic canonical + `AccountPool` rollback restoration when a failing side-chain's valid prefix does not surpass the old frontier, and winning-prefix commitment when it strictly surpasses the old frontier.
  3. `peer_penalty_attribution_spec`: Exact origin-peer quarantine, session-origin drop, and idempotence.

---

### 3.8 Phase 7 Suite — `test/bend/selector_rpc/` (4 Laws, 7 Mutants, 3 Go Faults) + Full-Node Exhaustive Suite
Formally proves Pillar momentum construction, verifier alignment, and descendant-inclusive work bounds *(while operational JSON-RPC/WS resource caps are verified in Go tests under `internal/rpc/` and Go `-overlay` faults)*:
- **Core Laws (`LAWS.bend`)**:
  1. `selector_momentum_spec`: Unified spec covering contracts-before-users, atomic `[ContractSend..., ContractReceive]` batches, skipped-address height contiguity without blocking other addresses, all 5 budgets, exact usage accounting, strict priority ordering, and valid fitting user acceptance.
  2. `selector_tiebreak_prefers_larger_hash_vs_pool_smaller_hash`: Explicitly proves and witnesses the intentional protocol distinction (`ContentSelector` `>` vs `AccountPool` `<`).
  3. **`selector_output_passes_verifier`**: Proves every momentum selection emitted by `ContentSelector` passes the modeled Bend verifier (`verify_selected_momentum`: phase ordering, independent 5-budget verification, kind-field validity, and whole contract batches).
  4. **`momentum_work_bounded`**: Proves total wire, proto content, user plasma, contract-block, and account-block work—explicitly including all `DescSpec` descendants—does not exceed any of the five momentum caps (`<=`) whenever `base_u` is within all five caps.

---

## 4. Harness Protocol & Container Specification (`test/bend/`)

### 4.1 Directory Structure
```text
test/bend/
├── Dockerfile                  # SHA-256 pinned Bend 2.0.40 release container (--network none)
├── Dockerfile.verdict          # Adds Lean 4.34.0 for `bend <rule>/PROOF.bend --verdict`
├── run.sh                      # 6-step orchestrator (PHASE=0..7 or PHASE=all)
├── mutants.py                  # Applies model mutants & judges `caught` vs `MISSED` byte-for-byte
├── node_faults.py              # Generates `go test -overlay` Go fault mutations & judges `bend-diff:`
├── summary.py                  # Verifies Step 6 sharded exhaustive counts & SHA-256 sequence digests
├── plus.py                     # Bend `+` affine multiplicity helper
├── common/arith.bend           # Shared proven Peano division/floor/mod lemmas
├── arith_abi/                  # Phase 0 suite (15 laws, 12 mutants)
├── storage_overlay/            # Phase 1 suite (14 laws, 16 mutants)
├── plasma/                     # Phase 2 suite A (24 laws, 35 mutants)
├── pool_recency/               # Phase 2 suite B (8 laws, 12 mutants)
├── elections_index/            # Phase 3 suite (13 laws, 14 mutants)
├── ledger/                     # Phase 4 suite A (17 laws, 24 mutants)
├── rewards/                    # Phase 4 suite B (29 laws, 32 mutants)
├── escrow/                     # Phase 5 suite A (18 laws, 17 mutants)
├── bridge_swap/                # Phase 5 suite B (16 laws, 18 mutants)
├── sync_reorg/                 # Phase 6 suite (5 laws, 9 mutants)
├── selector_rpc/               # Phase 7 suite (4 laws, 7 mutants)
└── *_test.go                   # //go:build bendrules full-stack node differential & exhaustive tests
```

### 4.2 Exact Stdout Protocol Required from Go `bendrules` Tests
- **Mismatch**:
  ```text
  bend-diff: <scenario-name>: the node and the model disagree
    node:  <node trace line>
    model: <model trace line>
  ```
- **Direct post-state invariant failure**: `bend-check: <scenario-name> step <idx>: <details>`
- **Unreadable state (`ERROR`, never `caught`)**: `bend-unreadable: <scenario-name>: the call could not be read back: <reason>`
- **Step 6 Exhaustive Shard Summary**:
  `exhaustive: test=<TestName> shard=<i>/<n> depth=<d> steps=<k> compared=<c> names=<sha256_hex> different=<diff>`
