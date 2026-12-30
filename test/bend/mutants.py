#!/usr/bin/env python3
"""Witnessed model mutant registry, applicator, and strict judge for go-zenon-v1.

Implements Step 3 of spec/09-BEND-FORMAL-VERIFICATION.md:
- Applies exact single-occurrence mutations to an isolated copy of test/bend/
  (never modifies production files in-place).
- Judges each mutant strictly:
    1. Unmutated witness.bend must exit 0 and print `True{}`.
    2. Mutated PROOF.bend --check-only must fail with `SOME PROOFS FAIL`
       (never `ALL PROOFS CHECK`, and never a silent parse/infra error).
    3. Mutated witness.bend must exit 0 and print `False{}`.
- Only a mutant satisfying ALL THREE conditions is marked `caught`.
"""

import argparse
import dataclasses
import os
import shutil
import sys
from typing import Dict, List, Optional, Tuple


@dataclasses.dataclass(frozen=True)
class Mutant:
    name: str
    rel_path: str
    old: str
    new: str
    description: str


MUTANTS: Dict[str, List[Mutant]] = {
    "arith_abi": [
        Mutant(
            name="floor-uses-trunc",
            rel_path="model.bend",
            old="Arith.Int.neg_of_nat(Arith.ceil_div(1n+p, b))",
            new="Arith.Int.neg_of_nat(Nat.div(1n+p, b))",
            description="FloorDiv on negative dividend uses truncating Nat.div instead of ceil_div",
        ),
        Mutant(
            name="limb-carry-dropped",
            rel_path="model.bend",
            old="+st1 = add_limb(base, a1, b1, step_carry(st0))",
            new="+st1 = add_limb(base, a1, b1, 0n)",
            description="u256_add drops carry from limb 0 into limb 1",
        ),
        Mutant(
            name="sub-borrow-dropped",
            rel_path="model.bend",
            old="+st1 = sub_limb(base, a1, b1, step_carry(st0))",
            new="+st1 = sub_limb(base, a1, b1, 0n)",
            description="u256_sub drops borrow from limb 0 into limb 1",
        ),
        Mutant(
            name="zero-minimal-writes-0x00",
            rel_path="model.bend",
            old="def minimal_empty_result() -> List<&2, Nat>:\n  Nil{}",
            new="def minimal_empty_result() -> List<&2, Nat>:\n  [0n]",
            description="ToMinimalBytes(0) emits [0x00] instead of empty slice []",
        ),
        Mutant(
            name="bech32-pad-false",
            rel_path="model.bend",
            old="def bech32_decode_pad() -> Bool:\n  True{}",
            new="def bech32_decode_pad() -> Bool:\n  False{}",
            description="Bech32 5->8 bit conversion uses pad=False instead of Zenon's pad=True",
        ),
        Mutant(
            name="abi-aliasing-budget-skipped",
            rel_path="model.bend",
            old="def abi_budget_check(buf_len: Nat, decoded: Nat, elem_len: Nat) -> Bool:\n  Nat.is_le(elem_len, Nat.sub(buf_len, decoded))",
            new="def abi_budget_check(buf_len: Nat, decoded: Nat, elem_len: Nat) -> Bool:\n  True{}",
            description="Issue #269 dynamic aliasing cumulative byte budget check disabled",
        ),
        Mutant(
            name="abi-aliasing-resets-decoded",
            rel_path="model.bend",
            old="def abi_next_decoded(decoded: Nat, elem_len: Nat) -> Nat:\n  Nat.add(decoded, elem_len)",
            new="def abi_next_decoded(decoded: Nat, elem_len: Nat) -> Nat:\n  0n",
            description="Issue #269 decoded byte counter resets to 0 after each element",
        ),
        Mutant(
            name="abi-bool-ignores-high-bytes",
            rel_path="model.bend",
            old="def abi_bool_hi_ok(hi: List<&2, Nat>) -> Bool:\n  all_zero(hi)",
            new="def abi_bool_hi_ok(hi: List<&2, Nat>) -> Bool:\n  True{}",
            description="ABI strict bool decoder ignores non-zero upper 31 padding bytes",
        ),
        Mutant(
            name="abi-trailing-bytes-ignored",
            rel_path="model.bend",
            old="def abi_trailing_len_ok(repacked_len: Nat, raw_len: Nat) -> Bool:\n  Nat.is_eq(Nat.add(repacked_len, 4n), raw_len)",
            new="def abi_trailing_len_ok(repacked_len: Nat, raw_len: Nat) -> Bool:\n  Nat.is_le(Nat.add(repacked_len, 4n), raw_len)",
            description="ABI trailing-bytes check accepts raw payloads longer than repacked+4",
        ),
        Mutant(
            name="abi-dynamic-array-adds-head-offset",
            rel_path="model.bend",
            old="def abi_fixed_dyn_array_has_outer_offset() -> Bool:\n  False{}",
            new="def abi_fixed_dyn_array_has_outer_offset() -> Bool:\n  True{}",
            description="Zenon T[N] of dynamic elements prepends an extraneous outer offset word",
        ),
        Mutant(
            name="u256-mul-high-limb-dropped",
            rel_path="model.bend",
            old=(
                "      hi4 = Nat.add(Nat.mul(a1, b3), Nat.add(Nat.mul(a2, b2), Nat.mul(a3, b1)))\n"
                "      hi5 = Nat.add(Nat.mul(a2, b3), Nat.mul(a3, b2))\n"
                "      hi6 = Nat.mul(a3, b3)\n"
                "      hi_total = Nat.add(c4, Nat.add(hi4, Nat.mul(base, Nat.add(hi5, Nat.mul(base, hi6)))))"
            ),
            new="      hi_total = c4",
            description="u256_mul overflow flag ignores upper cross-product limbs hi4/hi5/hi6",
        ),
        Mutant(
            name="amount-78-digits-accepted",
            rel_path="model.bend",
            old="def max_amount_digits() -> Nat:\n  77n",
            new="def max_amount_digits() -> Nat:\n  78n",
            description="JSON amount decimal cap raised from MaxAmountDigits=77 to 78",
        ),
    ],
    "storage_overlay": [
        Mutant(
            name="delete-falls-through-to-base",
            rel_path="model.bend",
            old="def overlay_deleted_result(hot: List<&2, KVEntry>, base: List<&2, KVEntry>, k: Nat) -> Maybe<&2, Nat>:\n  None{}",
            new="def overlay_deleted_result(hot: List<&2, KVEntry>, base: List<&2, KVEntry>, k: Nat) -> Maybe<&2, Nat>:\n  overlay_fallback_get(hot, base, k)",
            description="FlatOverlay.Get ignores Deleted tombstone and falls through to hot/base store",
        ),
        Mutant(
            name="reset-wipes-pre-save-writes",
            rel_path="model.bend",
            old="def overlay_reset_steps(d: Nat, undo: List<&2, UndoEntry>) -> Nat:\n  d",
            new="def overlay_reset_steps(d: Nat, undo: List<&2, UndoEntry>) -> Nat:\n  List.length(&2, UndoEntry, undo)",
            description="FlatOverlay.Reset rewinds entire undoLog to 0 instead of checkpoint depth d",
        ),
        Mutant(
            name="done-discards-writes",
            rel_path="model.bend",
            old="def overlay_done_keep() -> Bool:\n  True{}",
            new="def overlay_done_keep() -> Bool:\n  False{}",
            description="FlatOverlay.Done rewinds and discards writes since Save instead of committing",
        ),
        Mutant(
            name="changes-unsorted",
            rel_path="model.bend",
            old="def patch_sort_enabled() -> Bool:\n  True{}",
            new="def patch_sort_enabled() -> Bool:\n  False{}",
            description="FlatOverlay.Changes omits canonical ascending key sort",
        ),
        Mutant(
            name="rollback-restores-post-value",
            rel_path="model.bend",
            old="def rb_entry_put_existing(k: Nat, prior: Nat, post: Nat) -> PatchEntry:\n  PPut{k, prior}",
            new="def rb_entry_put_existing(k: Nat, prior: Nat, post: Nat) -> PatchEntry:\n  PPut{k, post}",
            description="RollbackPatch records post-image value instead of prior value on overwrite",
        ),
        Mutant(
            name="rollback-misses-prior-value-on-overwrite",
            rel_path="model.bend",
            old="def rb_entry_put_existing(k: Nat, prior: Nat, post: Nat) -> PatchEntry:\n  PPut{k, prior}",
            new="def rb_entry_put_existing(k: Nat, prior: Nat, post: Nat) -> PatchEntry:\n  PDel{k}",
            description="RollbackPatch emits PDel instead of restoring prior value on overwrite",
        ),
        Mutant(
            name="native-delete-skips-rollback-entry",
            rel_path="model.bend",
            old="def rb_entry_del_existing(k: Nat, prior: Nat) -> List<&2, PatchEntry>:\n  [PPut{k, prior}]",
            new="def rb_entry_del_existing(k: Nat, prior: Nat) -> List<&2, PatchEntry>:\n  Nil{}",
            description="Native frontier Delete omits rollback restoration entry for deleted existing key",
        ),
        Mutant(
            name="cache-delete-removes-height-marker",
            rel_path="model.bend",
            old="def cache_delete_writes_zero() -> Bool:\n  True{}",
            new="def cache_delete_writes_zero() -> Bool:\n  False{}",
            description="ChainCache Delete removes entry instead of writing explicit zero-marker at height",
        ),
        Mutant(
            name="cache-prune-deletes-baseline",
            rel_path="model.bend",
            old="def prune_should_drop(has_later: Bool) -> Bool:\n  has_later",
            new="def prune_should_drop(has_later: Bool) -> Bool:\n  True{}",
            description="pruneAccountCache drops all entries <= ackHeight including newest baseline",
        ),
        Mutant(
            name="cache-find-returns-higher-height",
            rel_path="model.bend",
            old="def cache_height_ok(h: Nat, target: Nat) -> Bool:\n  Nat.is_le(h, target)",
            new="def cache_height_ok(h: Nat, target: Nat) -> Bool:\n  True{}",
            description="ChainCache findValue ignores height <= target bound and returns future heights",
        ),
        Mutant(
            name="set-frontier-included-in-block-hash",
            rel_path="model.bend",
            old="def exclude_own_set_frontier() -> Bool:\n  True{}",
            new="def exclude_own_set_frontier() -> Bool:\n  False{}",
            description="AccountBlock ChangesHash fails to exclude store's own SetFrontier keys",
        ),
        Mutant(
            name="account-set-frontier-dropped-in-mom",
            rel_path="model.bend",
            old="def keep_acct_set_frontier_in_mom() -> Bool:\n  True{}",
            new="def keep_acct_set_frontier_in_mom() -> Bool:\n  False{}",
            description="Momentum ChangesHash erroneously filters out confirmed account SetFrontier keys",
        ),
        Mutant(
            name="overwrite-same-key-duplicates-patch",
            rel_path="model.bend",
            old="def dedup_patch_enabled() -> Bool:\n  True{}",
            new="def dedup_patch_enabled() -> Bool:\n  False{}",
            description="FlatOverlay.Changes emits duplicate entries when a key is overwritten",
        ),
        Mutant(
            name="delete-nonexistent-corrupts-base",
            rel_path="model.bend",
            old="def rb_entry_del_absent(k: Nat) -> List<&2, PatchEntry>:\n  Nil{}",
            new="def rb_entry_del_absent(k: Nat) -> List<&2, PatchEntry>:\n  [PPut{k, 0n}]",
            description="Deleting a nonexistent key emits spurious rollback Put(k, 0) corrupting base",
        ),
        Mutant(
            name="pop-leaves-patch-entry",
            rel_path="model.bend",
            old="def pop_clean_patches(hps: List<&2, HeightPatch>, h: Nat) -> List<&2, HeightPatch>:\n  hp_remove(hps, h)",
            new="def pop_clean_patches(hps: List<&2, HeightPatch>, h: Nat) -> List<&2, HeightPatch>:\n  hps",
            description="VersionedStore.Pop leaves forward/rollback patch records at popped height",
        ),
        Mutant(
            name="hot-cache-serves-stale-after-pop",
            rel_path="model.bend",
            old="def pop_update_hot(rb: List<&2, PatchEntry>, hot: List<&2, KVEntry>) -> List<&2, KVEntry>:\n  apply_patch(rb, hot)",
            new="def pop_update_hot(rb: List<&2, PatchEntry>, hot: List<&2, KVEntry>) -> List<&2, KVEntry>:\n  hot",
            description="VersionedStore.Pop forgets to apply rollback patch to HotStateCache",
        ),
    ],
    "plasma": [
        Mutant(
            name="fuse-accepts-below-min-amount",
            rel_path="model.bend",
            old="def fuse_min_check(min_amt: Nat, amt: Nat) -> Bool:\n  Nat.is_le(min_amt, amt)",
            new="def fuse_min_check(min_amt: Nat, amt: Nat) -> Bool:\n  True{}",
            description="Fuse accepts QSR amount strictly below FuseMinAmount",
        ),
        Mutant(
            name="fuse-ignores-unit-cost-multiple",
            rel_path="model.bend",
            old="def fuse_mult_check(unit_cost: Nat, amt: Nat) -> Bool:\n  Nat.is_eq(Nat.mod(amt, unit_cost), 0n)",
            new="def fuse_mult_check(unit_cost: Nat, amt: Nat) -> Bool:\n  True{}",
            description="Fuse accepts QSR amount that is not an exact multiple of CostPerFusionUnit",
        ),
        Mutant(
            name="fuse-double-credits-vault",
            rel_path="model.bend",
            old="def fuse_vault_credit(vault: Nat, amt: Nat) -> Nat:\n  Nat.add(vault, amt)",
            new="def fuse_vault_credit(vault: Nat, amt: Nat) -> Nat:\n  Nat.add(vault, Nat.mul(2n, amt))",
            description="Fuse double-credits PlasmaContract vault violating QSR supply conservation",
        ),
        Mutant(
            name="fuse-wrong-expiration-offset",
            rel_path="model.bend",
            old="def fuse_exp_height(cur_h: Nat, exp_dur: Nat) -> Nat:\n  Nat.add(cur_h, exp_dur)",
            new="def fuse_exp_height(cur_h: Nat, exp_dur: Nat) -> Nat:\n  cur_h",
            description="Fuse sets expirationHeight = cur_h instead of cur_h + FuseExpiration",
        ),
        Mutant(
            name="cancel-allows-early-revoke",
            rel_path="model.bend",
            old="def cancel_exp_check(cur_h: Nat, exp_h: Nat) -> Bool:\n  Nat.is_le(exp_h, cur_h)",
            new="def cancel_exp_check(cur_h: Nat, exp_h: Nat) -> Bool:\n  True{}",
            description="CancelFuse allows revoking a fusion entry before expirationHeight",
        ),
        Mutant(
            name="cancel-allows-non-owner",
            rel_path="model.bend",
            old="def cancel_owner_check(caller: Nat, owner: Nat) -> Bool:\n  Nat.is_eq(caller, owner)",
            new="def cancel_owner_check(caller: Nat, owner: Nat) -> Bool:\n  True{}",
            description="CancelFuse permits a non-owner caller to cancel and hijack refund",
        ),
        Mutant(
            name="fusion-plasma-ignores-max-cap",
            rel_path="model.bend",
            old="def fuse_cap_units(raw_units: Nat, max_units: Nat) -> Nat:\n  nat_min(raw_units, max_units)",
            new="def fuse_cap_units(raw_units: Nat, max_units: Nat) -> Nat:\n  raw_units",
            description="Fused plasma omits MaxFusionPlasmaForAccount unit cap",
        ),
        Mutant(
            name="submit-ignores-pending-in-cap",
            rel_path="model.bend",
            old="def submit_check(cap: Nat, used: Nat, pending: Nat, fused: Nat) -> Bool:\n  Nat.is_le(Nat.add(used, Nat.add(pending, fused)), cap)",
            new="def submit_check(cap: Nat, used: Nat, pending: Nat, fused: Nat) -> Bool:\n  Nat.is_le(Nat.add(used, fused), cap)",
            description="Submit plasma cap check ignores pending unconfirmed pool plasma",
        ),
        Mutant(
            name="confirm-blocked-by-pending",
            rel_path="model.bend",
            old="def confirm_check(cap: Nat, used: Nat, pending: Nat, fused: Nat) -> Bool:\n  Nat.is_le(Nat.add(used, fused), cap)",
            new="def confirm_check(cap: Nat, used: Nat, pending: Nat, fused: Nat) -> Bool:\n  Nat.is_le(Nat.add(used, Nat.add(pending, fused)), cap)",
            description="Stateless Confirm erroneously includes mempool pending plasma in cap check",
        ),
        Mutant(
            name="tick-drops-pending-without-confirm",
            rel_path="model.bend",
            old="def tick_promote_used(used: Nat, conf: Nat) -> Nat:\n  Nat.add(used, conf)",
            new="def tick_promote_used(used: Nat, conf: Nat) -> Nat:\n  used",
            description="Tick drops pending without promoting confirmed fused plasma into used",
        ),
        Mutant(
            name="selector-releases-used-on-skip",
            rel_path="model.bend",
            old="def release_on_skip(f: Nat) -> Nat:\n  0n",
            new="def release_on_skip(f: Nat) -> Nat:\n  f",
            description="ContentSelector erroneously releases fused plasma for skipped/rejected blocks",
        ),
        Mutant(
            name="pow-unsigned-d1-nonzero",
            rel_path="model.bend",
            old="def pow_unsigned_one() -> Nat:\n  0n",
            new="def pow_unsigned_one() -> Nat:\n  1n",
            description="GetTargetByDifficulty(1) returns nonzero instead of 0",
        ),
        Mutant(
            name="pow-unsigned-uses-quotient-not-complement",
            rel_path="model.bend",
            old="def pow_unsigned_gt1(+mod_w: Nat, d: Nat) -> Nat:\n  Nat.sub(mod_w, Nat.div(mod_w, d))",
            new="def pow_unsigned_gt1(+mod_w: Nat, d: Nat) -> Nat:\n  Nat.div(mod_w, d)",
            description="GetTargetByDifficulty returns M/D instead of M - M/D inverting monotonicity",
        ),
        Mutant(
            name="pow-legacy-uses-unsigned-above-half",
            rel_path="model.bend",
            old="def pow_legacy_wrap_enabled() -> Bool:\n  True{}",
            new="def pow_legacy_wrap_enabled() -> Bool:\n  False{}",
            description="PR #346 GetTargetByDifficultyLegacy disables pre-spork signed wrap for D >= 2^(w-1)",
        ),
        Mutant(
            name="pow-legacy-max-diff-nonzero",
            rel_path="model.bend",
            old="def pow_legacy_m1(mod_w: Nat) -> Nat:\n  0n",
            new="def pow_legacy_m1(mod_w: Nat) -> Nat:\n  mod_w",
            description="PR #346 legacy wrap at D = 2^w - 1 returns nonzero instead of 0",
        ),
        Mutant(
            name="pow-strict-uses-legacy",
            rel_path="model.bend",
            old="def pow_use_legacy(strict_pow: Bool, is_dp: Bool) -> Bool:\n  Bool.and(Bool.not(strict_pow), Bool.not(is_dp))",
            new="def pow_use_legacy(strict_pow: Bool, is_dp: Bool) -> Bool:\n  Bool.not(is_dp)",
            description="Strict PoW verification falls back to legacy signed wrap pre-spork",
        ),
        Mutant(
            name="pow-plasma-ignores-cap",
            rel_path="model.bend",
            old="def pow_plasma_cap_apply(raw: Nat, max_pow: Nat) -> Nat:\n  nat_min(max_pow, raw)",
            new="def pow_plasma_cap_apply(raw: Nat, max_pow: Nat) -> Nat:\n  raw",
            description="PoWPlasma omits MaxPoWPlasmaForAccountBlock cap",
        ),
        Mutant(
            name="base-plasma-embedded-nonzero",
            rel_path="model.bend",
            old="def base_plasma_embedded(base: Nat) -> BaseSplit:\n  BS{0n, 0n}",
            new="def base_plasma_embedded(base: Nat) -> BaseSplit:\n  BS{base, 0n}",
            description="ComputeBasePlasma charges base plasma to embedded sender instead of (0, 0)",
        ),
        Mutant(
            name="base-plasma-pure-fused-swapped",
            rel_path="model.bend",
            old="def base_plasma_pure_fused(base: Nat) -> BaseSplit:\n  BS{base, 0n}",
            new="def base_plasma_pure_fused(base: Nat) -> BaseSplit:\n  BS{0n, base}",
            description="ComputeBasePlasma swaps (B, 0) to (0, B) for pure-fused blocks",
        ),
        Mutant(
            name="base-plasma-mixed-drops-remainder",
            rel_path="model.bend",
            old="def base_plasma_mixed_bw(base: Nat, bf: Nat, p: Nat, denom: Nat) -> Nat:\n  Nat.sub(base, bf)",
            new="def base_plasma_mixed_bw(base: Nat, bf: Nat, p: Nat, denom: Nat) -> Nat:\n  Nat.div(Nat.mul(p, base), denom)",
            description="ComputeBasePlasma floors B_W independently dropping rounding remainder so B_F + B_W < B",
        ),
        Mutant(
            name="base-plasma-mixed-swaps-weights",
            rel_path="model.bend",
            old="def base_plasma_mixed_weights(fused: Nat, pow_p: Nat, pf: Nat, pw: Nat) -> Nat & Nat:\n  (Nat.mul(fused, pw), Nat.mul(pow_p, pf))",
            new="def base_plasma_mixed_weights(fused: Nat, pow_p: Nat, pf: Nat, pw: Nat) -> Nat & Nat:\n  (Nat.mul(fused, pf), Nat.mul(pow_p, pw))",
            description="ComputeBasePlasma multiplies fused by P_F and pow by P_W instead of cross-weighting",
        ),
        Mutant(
            name="valid-price-divides-after-mul",
            rel_path="model.bend",
            old="def valid_price_rhs(base: Nat, pf: Nat, pw: Nat, scale_b: Nat, scale_p: Nat) -> Nat:\n  Nat.mul(Nat.div(Nat.mul(scale_b, pf), scale_p), Nat.mul(pw, base))",
            new="def valid_price_rhs(base: Nat, pf: Nat, pw: Nat, scale_b: Nat, scale_p: Nat) -> Nat:\n  Nat.div(Nat.mul(Nat.mul(scale_b, pf), Nat.mul(pw, base)), scale_p)",
            description="ValidPrice divides by PriceScaleFactor after multiplying P_W*B instead of pre-mul truncation",
        ),
        Mutant(
            name="valid-price-uses-strict-gt",
            rel_path="model.bend",
            old="def valid_price_cmp(rhs: Nat, lhs: Nat) -> Bool:\n  Nat.is_le(rhs, lhs)",
            new="def valid_price_cmp(rhs: Nat, lhs: Nat) -> Bool:\n  Nat.is_lt(rhs, lhs)",
            description="ValidPrice requires strict > instead of >= rejecting exact-threshold blocks",
        ),
        Mutant(
            name="higher-price-omits-base-scaling",
            rel_path="model.bend",
            old="def higher_price_cmp(pv_a: Nat, base_a: Nat, pv_b: Nat, base_b: Nat) -> Cmp:\n  Nat.cmp(Nat.mul(pv_a, base_b), Nat.mul(pv_b, base_a))",
            new="def higher_price_cmp(pv_a: Nat, base_a: Nat, pv_b: Nat, base_b: Nat) -> Cmp:\n  Nat.cmp(pv_a, pv_b)",
            description="HigherPrice compares raw PriceValue without cross-multiplying BasePlasma",
        ),
        Mutant(
            name="dp-step-down-uses-quo",
            rel_path="model.bend",
            old="def next_price_neg_div(x: Arith.Int, b: Nat) -> Arith.Int:\n  Arith.Int.floor_div(x, b)",
            new="def next_price_neg_div(x: Arith.Int, b: Nat) -> Arith.Int:\n  Arith.Int.trunc_div(x, b)",
            description="NextResourcePrice step-down uses Go big.Int.Quo (TruncDiv) instead of Euclidean FloorDiv stalling price decay",
        ),
        Mutant(
            name="dp-exact-target-clamps-or-changes",
            rel_path="model.bend",
            old="def next_price_exact_eq(p: Nat) -> Nat:\n  p",
            new="def next_price_exact_eq(p: Nat) -> Nat:\n  1n+p",
            description="NextResourcePrice mutates price when usage == target instead of returning exact P",
        ),
        Mutant(
            name="dp-ignores-min-resource-price",
            rel_path="model.bend",
            old="def next_price_apply_floor(min_price: Nat, x: Nat) -> Nat:\n  nat_max(min_price, x)",
            new="def next_price_apply_floor(min_price: Nat, x: Nat) -> Nat:\n  x",
            description="NextResourcePrice omits MinResourcePrice lower floor",
        ),
        Mutant(
            name="dp-ignores-pmax-clamp",
            rel_path="model.bend",
            old="def next_price_clamp_max(x: Nat, p_max: Nat) -> Nat:\n  nat_min(x, p_max)",
            new="def next_price_clamp_max(x: Nat, p_max: Nat) -> Nat:\n  x",
            description="NextResourcePrice omits P_max upper step-change clamp",
        ),
        Mutant(
            name="dp-ignores-pmin-clamp",
            rel_path="model.bend",
            old="def next_price_clamp_min(p1: Nat, p_min: Nat) -> Nat:\n  nat_max(p1, p_min)",
            new="def next_price_clamp_min(p1: Nat, p_min: Nat) -> Nat:\n  p1",
            description="NextResourcePrice omits P_min lower step-change clamp",
        ),
        Mutant(
            name="dp-step-up-subtracts-delta",
            rel_path="model.bend",
            old="def next_price_step_up_apply(p: Nat, delta: Nat) -> Nat:\n  Nat.add(p, delta)",
            new="def next_price_step_up_apply(p: Nat, delta: Nat) -> Nat:\n  Nat.sub(p, delta)",
            description="NextResourcePrice subtracts delta instead of adding when usage > target",
        ),
        Mutant(
            name="spork-active-at-height-one",
            rel_path="model.bend",
            old="def spork_height_one_blocked() -> Bool:\n  True{}",
            new="def spork_height_one_blocked() -> Bool:\n  False{}",
            description="IsSporkActiveAt fails to force False at genesis height 1",
        ),
        Mutant(
            name="spork-activation-no-delay",
            rel_path="model.bend",
            old="def spork_activation_delay() -> Nat:\n  6n",
            new="def spork_activation_delay() -> Nat:\n  0n",
            description="Spork activation sets enforcementHeight = cur_h instead of cur_h + 6",
        ),
        Mutant(
            name="spork-allows-reactivation",
            rel_path="model.bend",
            old="def spork_allow_reactivate() -> Bool:\n  False{}",
            new="def spork_allow_reactivate() -> Bool:\n  True{}",
            description="Spork allows reactivating an already-activated spork violating irreversibility",
        ),
        Mutant(
            name="spork-strict-gt-enforcement",
            rel_path="model.bend",
            old="def spork_height_le_check(eh: Nat, q: Nat) -> Bool:\n  Nat.is_le(eh, q)",
            new="def spork_height_le_check(eh: Nat, q: Nat) -> Bool:\n  Nat.is_lt(eh, q)",
            description="IsSporkActiveAt uses strict > enforcementHeight instead of >= enforcementHeight",
        ),
        Mutant(
            name="plasma-vars-allows-target-sum-exceed-max-base",
            rel_path="model.bend",
            old="def plasma_vars_pow_bound(max_base: Nat, fused_t: Nat, pow_t: Nat) -> Bool:\n  Nat.is_le(pow_t, Nat.sub(max_base, fused_t))",
            new="def plasma_vars_pow_bound(max_base: Nat, fused_t: Nat, pow_t: Nat) -> Bool:\n  Nat.is_le(pow_t, max_base)",
            description="PlasmaVariables.Validate checks powTarget <= maxBase instead of fusedTarget + powTarget <= maxBase",
        ),
    ],
    "pool_recency": [
        Mutant(
            name="sequencer-lifo-order",
            rel_path="model.bend",
            old="def seq_front_index(cur: Nat, num: Nat) -> Nat:\n  cur",
            new="def seq_front_index(cur: Nat, num: Nat) -> Nat:\n  Nat.sub(num, 1n)",
            description="Embedded sequencer reads newest slot (LIFO) instead of cursor (FIFO)",
        ),
        Mutant(
            name="sequencer-pop-skips-two",
            rel_path="model.bend",
            old="def seq_pop_next(cur: Nat) -> Nat:\n  1n+cur",
            new="def seq_pop_next(cur: Nat) -> Nat:\n  2n+cur",
            description="SequencerPop advances embedded cursor by 2 instead of 1",
        ),
        Mutant(
            name="receive-deletes-permanent-unreceived",
            rel_path="model.bend",
            old="def confirm_receive_keep_unreceived() -> Bool:\n  True{}",
            new="def confirm_receive_keep_unreceived() -> Bool:\n  False{}",
            description="ConfirmReceive deletes permanent [0x04] unreceived index instead of keeping it",
        ),
        Mutant(
            name="sender-mailbox-writes-recipient",
            rel_path="model.bend",
            old="def confirm_receive_hdr_owner(sender: Nat, recipient: Nat) -> Nat:\n  sender",
            new="def confirm_receive_hdr_owner(sender: Nat, recipient: Nat) -> Nat:\n  recipient",
            description="ConfirmReceive records [0x06] receiving header in recipient mailbox instead of sender",
        ),
        Mutant(
            name="recency-active-before-dp-spork",
            rel_path="model.bend",
            old="def recency_dp_gate(dp_active: Bool) -> Bool:\n  dp_active",
            new="def recency_dp_gate(dp_active: Bool) -> Bool:\n  True{}",
            description="Issue #227 recency check enforced even before DynamicPlasmaSpork activates",
        ),
        Mutant(
            name="recency-blocks-embedded",
            rel_path="model.bend",
            old="def recency_exempt_embedded(is_embedded: Bool) -> Bool:\n  is_embedded",
            new="def recency_exempt_embedded(is_embedded: Bool) -> Bool:\n  False{}",
            description="Issue #227 recency check fails to exempt embedded contract blocks",
        ),
        Mutant(
            name="recency-skips-canonical-check",
            rel_path="model.bend",
            old="def recency_canonical_ok(canon: List<&2, HashHeight>, ma: HashHeight) -> Bool:\n  hh_mem(canon, ma)",
            new="def recency_canonical_ok(canon: List<&2, HashHeight>, ma: HashHeight) -> Bool:\n  True{}",
            description="Issue #227 recency check accepts non-canonical MomentumAcknowledged",
        ),
        Mutant(
            name="recency-allows-stale-spork-ack",
            rel_path="model.bend",
            old="def recency_spork_stale(ma_h: Nat, min_h: Nat) -> Bool:\n  Nat.is_lt(ma_h, min_h)",
            new="def recency_spork_stale(ma_h: Nat, min_h: Nat) -> Bool:\n  False{}",
            description="Issue #227 recency check accepts ack predating an enforced spork",
        ),
        Mutant(
            name="recency-keeps-descendants-after-evict",
            rel_path="model.bend",
            old="def recency_evict_stops_chain() -> Bool:\n  True{}",
            new="def recency_evict_stops_chain() -> Bool:\n  False{}",
            description="Recency eviction keeps higher-height descendants after a failing block",
        ),
        Mutant(
            name="pool-tiebreak-prefers-larger-hash",
            rel_path="model.bend",
            old="def pool_hash_tiebreak(h1: Nat, h2: Nat) -> Bool:\n  Nat.is_lt(h1, h2)",
            new="def pool_hash_tiebreak(h1: Nat, h2: Nat) -> Bool:\n  Nat.is_gt(h1, h2)",
            description="AccountPool uncommitted fork tie-break prefers larger hash instead of smaller hash",
        ),
        Mutant(
            name="pool-replaces-embedded-changes-hash",
            rel_path="model.bend",
            old="def pool_embedded_is_protected(is_embedded: Bool, changes_hash: Nat) -> Bool:\n  Bool.and(is_embedded, Nat.is_gt(changes_hash, 0n))",
            new="def pool_embedded_is_protected(is_embedded: Bool, changes_hash: Nat) -> Bool:\n  False{}",
            description="AccountPool allows uncommitted forks to replace embedded blocks with non-zero ChangesHash",
        ),
        Mutant(
            name="force-add-drops-higher-blocks",
            rel_path="model.bend",
            old="def force_add_should_replay_higher() -> Bool:\n  True{}",
            new="def force_add_should_replay_higher() -> Bool:\n  False{}",
            description="AccountPool ForceAdd drops higher uncommitted blocks instead of replaying them",
        ),
    ],
    "elections_index": [
        Mutant(
            name="index-forgets-old-pillar-on-redelegate",
            rel_path="model.bend",
            old="def idx_redelegate_sub_old(w: Nat, bal: Nat) -> Nat:\n  Nat.sub(w, bal)",
            new="def idx_redelegate_sub_old(w: Nat, bal: Nat) -> Nat:\n  w",
            description="DelegationIndex omits subtracting backer ZNN balance from old pillar on re-delegation",
        ),
        Mutant(
            name="index-keeps-revoked-pillar-weight",
            rel_path="model.bend",
            old="def idx_revoke_remove_enabled() -> Bool:\n  True{}",
            new="def idx_revoke_remove_enabled() -> Bool:\n  False{}",
            description="DelegationIndex retains revoked pillar weight instead of zeroing/removing entry",
        ),
        Mutant(
            name="index-misses-receiver-znn-credit",
            rel_path="model.bend",
            old="def idx_transfer_credit_to(w: Nat, amt: Nat) -> Nat:\n  Nat.add(w, amt)",
            new="def idx_transfer_credit_to(w: Nat, amt: Nat) -> Nat:\n  w",
            description="DelegationIndex skips crediting receiver's active delegated pillar on ZNN transfer",
        ),
        Mutant(
            name="index-drifts-on-rollback",
            rel_path="model.bend",
            old="def idx_rollback_apply_enabled() -> Bool:\n  True{}",
            new="def idx_rollback_apply_enabled() -> Bool:\n  False{}",
            description="DelegationIndex fails to revert indexed weights on Rollback causing index drift",
        ),
        Mutant(
            name="momentum-before-time-allows-equal",
            rel_path="model.bend",
            old="def before_time_cmp(m_ts: Nat, t: Nat) -> Bool:\n  Nat.is_lt(m_ts, t)",
            new="def before_time_cmp(m_ts: Nat, t: Nat) -> Bool:\n  Nat.is_le(m_ts, t)",
            description="GetMomentumBeforeTime accepts timestamp == t instead of strictly < t",
        ),
        Mutant(
            name="tick-1-uses-tick-formula",
            rel_path="model.bend",
            old="def proof_time_tick1(t0: Nat, tick_dur: Nat) -> Nat:\n  Nat.add(t0, 1n)",
            new="def proof_time_tick1(t0: Nat, tick_dur: Nat) -> Nat:\n  Nat.add(t0, tick_dur)",
            description="genProofTime(1) uses T0 + tick_dur instead of Zenon's Genesis + 1 special case",
        ),
        Mutant(
            name="unselected-top15-dropped-from-groupB",
            rel_path="model.bend",
            old="def select_append_unselected(groupB0: List<&2, PillarDeleg>, unselected: List<&2, PillarDeleg>) -> List<&2, PillarDeleg>:\n  List.append(&2, PillarDeleg, groupB0, unselected)",
            new="def select_append_unselected(groupB0: List<&2, PillarDeleg>, unselected: List<&2, PillarDeleg>) -> List<&2, PillarDeleg>:\n  groupB0",
            description="SelectProducers drops unselected groupA pillars instead of appending them to groupB",
        ),
        Mutant(
            name="groupB-resorted-after-append",
            rel_path="model.bend",
            old="def select_maybe_resort_groupB(groupB: List<&2, PillarDeleg>) -> List<&2, PillarDeleg>:\n  groupB",
            new="def select_maybe_resort_groupB(groupB: List<&2, PillarDeleg>) -> List<&2, PillarDeleg>:\n  sort_pd_by_weight(groupB)",
            description="SelectProducers erroneously re-sorts groupB after appending unselected groupA pillars",
        ),
        Mutant(
            name="compound-caches-unfinished-epoch",
            rel_path="model.bend",
            old="def should_cache_point(frontier_ts: Nat, end_ts: Nat) -> Bool:\n  Nat.is_le(end_ts, frontier_ts)",
            new="def should_cache_point(frontier_ts: Nat, end_ts: Nat) -> Bool:\n  True{}",
            description="PointStore caches unfinished period/epoch points to DB before end_ts <= frontier_ts",
        ),
        Mutant(
            name="compound-divides-by-288-when-partial",
            rel_path="model.bend",
            old="def compound_avg_weight(weight_sum: Nat, num_present: Nat, max_ticks: Nat) -> Nat:\n  Nat.div(weight_sum, num_present)",
            new="def compound_avg_weight(weight_sum: Nat, num_present: Nat, max_ticks: Nat) -> Nat:\n  Nat.div(weight_sum, max_ticks)",
            description="CompoundPoint divides partial epoch weight sum by hardcoded max_ticks (288) instead of numPresent",
        ),
        Mutant(
            name="reorg-keeps-stale-period-point",
            rel_path="model.bend",
            old="def db_end_hash_matches(db_end: Nat, canon_end: Nat) -> Bool:\n  Nat.is_eq(db_end, canon_end)",
            new="def db_end_hash_matches(db_end: Nat, canon_end: Nat) -> Bool:\n  True{}",
            description="PointStore skips EndHash check on cached DB period/epoch points after a reorg",
        ),
        Mutant(
            name="sort-pd-tiebreak-descending-name",
            rel_path="model.bend",
            old="def sort_pd_tie_lt(na: Nat, nb: Nat) -> Bool:\n  Nat.is_lt(na, nb)",
            new="def sort_pd_tie_lt(na: Nat, nb: Nat) -> Bool:\n  Nat.is_gt(na, nb)",
            description="SortPDByWeight breaks equal-weight ties descending by Name instead of ascending",
        ),
        Mutant(
            name="pillar-own-stake-counted-without-delegation",
            rel_path="model.bend",
            old="def idx_register_own_stake(stake: Nat) -> Nat:\n  0n",
            new="def idx_register_own_stake(stake: Nat) -> Nat:\n  stake",
            description="DelegationIndex erroneously adds pillar's own registration stake without explicit delegation",
        ),
        Mutant(
            name="off-grid-timestamp-accepted",
            rel_path="model.bend",
            old="def slot_on_grid_check(rem: Nat) -> Bool:\n  Nat.is_eq(rem, 0n)",
            new="def slot_on_grid_check(rem: Nat) -> Bool:\n  True{}",
            description="VerifySlotProducer accepts off-grid momentum timestamps with (ts - t0) % slot_dur != 0",
        ),
    ],
    "ledger": [
        Mutant(
            name="send-does-not-debit",
            rel_path="model.bend",
            old="def send_debit_amount(amt: Nat) -> Nat:\n  amt",
            new="def send_debit_amount(amt: Nat) -> Nat:\n  0n",
            description="Send creates unreceived entry without debiting sender balance (violates value conservation)",
        ),
        Mutant(
            name="send-allows-overspend",
            rel_path="model.bend",
            old="def send_balance_ok(bal: Nat, amt: Nat) -> Bool:\n  Nat.is_le(amt, bal)",
            new="def send_balance_ok(bal: Nat, amt: Nat) -> Bool:\n  True{}",
            description="Send skips balance >= amount check and permits overspending",
        ),
        Mutant(
            name="send-skips-height-contig",
            rel_path="model.bend",
            old="def send_height_ok(h: Nat, cur_h: Nat) -> Bool:\n  Nat.is_eq(h, 1n+cur_h)",
            new="def send_height_ok(h: Nat, cur_h: Nat) -> Bool:\n  True{}",
            description="Send skips strict 1 + height account contiguity check",
        ),
        Mutant(
            name="send-auto-confirms",
            rel_path="model.bend",
            old="def send_initial_confirmed() -> Bool:\n  False{}",
            new="def send_initial_confirmed() -> Bool:\n  True{}",
            description="Send enqueues send block as already confirmed without a momentum",
        ),
        Mutant(
            name="receive-skips-height-contig",
            rel_path="model.bend",
            old="def recv_height_ok(h: Nat, cur_h: Nat) -> Bool:\n  Nat.is_eq(h, 1n+cur_h)",
            new="def recv_height_ok(h: Nat, cur_h: Nat) -> Bool:\n  True{}",
            description="Receive skips strict 1 + height account contiguity check",
        ),
        Mutant(
            name="receive-allows-unconfirmed",
            rel_path="model.bend",
            old="def recv_check_confirmed(conf: Bool) -> Bool:\n  conf",
            new="def recv_check_confirmed(conf: Bool) -> Bool:\n  True{}",
            description="Receive allows claiming an unconfirmed send before momentum confirmation",
        ),
        Mutant(
            name="receive-allows-double-spend",
            rel_path="model.bend",
            old="def recv_mark_done() -> Bool:\n  True{}",
            new="def recv_mark_done() -> Bool:\n  False{}",
            description="Receive fails to mark send as received, permitting double-receive",
        ),
        Mutant(
            name="receive-ignores-strict-addressee",
            rel_path="model.bend",
            old="def recv_addressee_ok(strict: Bool, recv: Nat, to: Nat) -> Bool:\n  Bool.or(Bool.not(strict), Nat.is_eq(recv, to))",
            new="def recv_addressee_ok(strict: Bool, recv: Nat, to: Nat) -> Bool:\n  True{}",
            description="Receive ignores strict addressee match and lets wrong account claim send",
        ),
        Mutant(
            name="mainnet-gate-allows-non-mainnet-mismatch",
            rel_path="model.bend",
            old="def allow_mismatch_chain_ok(chain_id: Nat) -> Bool:\n  Nat.is_eq(chain_id, 1n)",
            new="def allow_mismatch_chain_ok(chain_id: Nat) -> Bool:\n  True{}",
            description="Mainnet 10,109,240 receiver-mismatch exemption leaks to non-mainnet chains",
        ),
        Mutant(
            name="mainnet-gate-uses-le-instead-of-lt",
            rel_path="model.bend",
            old="def allow_mismatch_height_ok(frontier_h: Nat, gate_h: Nat) -> Bool:\n  Nat.is_lt(frontier_h, gate_h)",
            new="def allow_mismatch_height_ok(frontier_h: Nat, gate_h: Nat) -> Bool:\n  Nat.is_le(frontier_h, gate_h)",
            description="Mainnet 10,109,240 gate uses <= instead of < (off-by-one at gate height)",
        ),
        Mutant(
            name="momentum-credits-balance",
            rel_path="model.bend",
            old="def confirm_momentum_credit_bonus() -> Nat:\n  0n",
            new="def confirm_momentum_credit_bonus() -> Nat:\n  1n",
            description="ConfirmMomentum mints balance instead of only flipping confirmed flags",
        ),
        Mutant(
            name="embedded-refund-spork-ignores-deposit",
            rel_path="model.bend",
            old="def emb_empty_deposit_enabled(refund_spork: Bool) -> Bool:\n  refund_spork",
            new="def emb_empty_deposit_enabled(refund_spork: Bool) -> Bool:\n  False{}",
            description="Post-spork contract-to-contract empty-data receive ignores deposit fast-path",
        ),
        Mutant(
            name="rollback-stalls-post-spork-contract",
            rel_path="model.bend",
            old="def rollback_contract_transfer_enabled(refund_spork: Bool) -> Bool:\n  refund_spork",
            new="def rollback_contract_transfer_enabled(refund_spork: Bool) -> Bool:\n  False{}",
            description="rollbackEmbedded stalls contract-sender refund even after EmbeddedRefundSpork",
        ),
        Mutant(
            name="bsearch-skips-mid-on-left",
            rel_path="model.bend",
            old="def bsearch_left_hi(mid: Nat) -> Nat:\n  mid",
            new="def bsearch_left_hi(mid: Nat) -> Nat:\n  Nat.sub(mid, 1n)",
            description="Recovery binary search shrinks right bound to mid-1 when mid is active (misses exact earliest height)",
        ),
        Mutant(
            name="spork-active-at-height-one",
            rel_path="model.bend",
            old="def spork_height_above_one(h: Nat) -> Bool:\n  Nat.is_gt(h, 1n)",
            new="def spork_height_above_one(h: Nat) -> Bool:\n  True{}",
            description="Spork activation check omits height > 1 guard (spork erroneously active at height 1)",
        ),
        Mutant(
            name="burn-recovery-allows-non-burn",
            rel_path="model.bend",
            old="def burn_recovery_selector_ok(is_token_burn: Bool) -> Bool:\n  is_token_burn",
            new="def burn_recovery_selector_ok(is_token_burn: Bool) -> Bool:\n  True{}",
            description="Contract receive recovery height fallback accepts non-Token.Burn() methods",
        ),
        Mutant(
            name="emb-refund-mints-double",
            rel_path="model.bend",
            old="def emb_refund_amount(+a: Nat) -> Nat:\n  a",
            new="def emb_refund_amount(+a: Nat) -> Nat:\n  Nat.add(a, a)",
            description="Embedded rollback refund doubles returned amount violating value conservation",
        ),
        Mutant(
            name="hardening-leaks-recency-when-off",
            rel_path="model.bend",
            old="def hardening_recency_gate(spork_on: Bool) -> Bool:\n  spork_on",
            new="def hardening_recency_gate(spork_on: Bool) -> Bool:\n  True{}",
            description="Spork-gated acknowledgement recency leaks when spork is off breaking v0.0.10 parity",
        ),
        Mutant(
            name="hardening-leaks-bridge-redeem-when-off",
            rel_path="model.bend",
            old="def hardening_bridge_gate(spork_on: Bool) -> Bool:\n  spork_on",
            new="def hardening_bridge_gate(spork_on: Bool) -> Bool:\n  True{}",
            description="Bridge.Redeem dispatches when BridgeAndLiquiditySpork is off breaking pre-spork ErrContractDoesntExist parity",
        ),
        Mutant(
            name="verify-skips-plasma-cap",
            rel_path="model.bend",
            old="def verify_plasma_ok(used_plasma: Nat, plasma_cap: Nat) -> Bool:\n  Nat.is_le(used_plasma, plasma_cap)",
            new="def verify_plasma_ok(used_plasma: Nat, plasma_cap: Nat) -> Bool:\n  True{}",
            description="Composed block verifier skips plasma cap bound",
        ),
        Mutant(
            name="verify-skips-pow-target",
            rel_path="model.bend",
            old="def verify_pow_cmp(pow_target: Nat, pow_val: Nat) -> Bool:\n  Nat.is_le(pow_target, pow_val)",
            new="def verify_pow_cmp(pow_target: Nat, pow_val: Nat) -> Bool:\n  True{}",
            description="Composed block verifier skips PoW target threshold check",
        ),
        Mutant(
            name="verify-skips-recency-post-dp",
            rel_path="model.bend",
            old="def verify_recency_user_ok(canon_ok: Bool, ma_recent: Bool) -> Bool:\n  Bool.and(canon_ok, ma_recent)",
            new="def verify_recency_user_ok(canon_ok: Bool, ma_recent: Bool) -> Bool:\n  True{}",
            description="Composed block verifier skips post-DP user acknowledgement recency check",
        ),
        Mutant(
            name="token-burn-allows-total-underflow",
            rel_path="model.bend",
            old="def token_burn_total_ok(total_supply: Nat, burn_amt: Nat) -> Bool:\n  Nat.is_le(burn_amt, total_supply)",
            new="def token_burn_total_ok(total_supply: Nat, burn_amt: Nat) -> Bool:\n  True{}",
            description="PR #359 Token.Burn allows burn amount exceeding totalSupply (supply underflow)",
        ),
        Mutant(
            name="token-burn-allows-nonmintable-max-underflow",
            rel_path="model.bend",
            old="def token_burn_max_ok(max_supply: Nat, burn_amt: Nat) -> Bool:\n  Nat.is_le(burn_amt, max_supply)",
            new="def token_burn_max_ok(max_supply: Nat, burn_amt: Nat) -> Bool:\n  True{}",
            description="PR #359 Token.Burn allows non-mintable burn amount exceeding maxSupply",
        ),
    ],
    "rewards": [
        Mutant(
            name="znn-tail-emission-zeroed",
            rel_path="model.bend",
            old="def znn_tail_units() -> Nat:\n  3n",
            new="def znn_tail_units() -> Nat:\n  0n",
            description="NetworkZnnRewardConfig zeroes tail emission for ticks >= 10 instead of 4,320 ZNN/epoch",
        ),
        Mutant(
            name="qsr-tail-emission-inflated",
            rel_path="model.bend",
            old="def qsr_tail_units() -> Nat:\n  1n",
            new="def qsr_tail_units() -> Nat:\n  2n",
            description="NetworkQsrRewardConfig inflates tail emission for ticks >= 7 above 5,000 QSR/epoch",
        ),
        Mutant(
            name="znn-shares-exceed-100pct",
            rel_path="model.bend",
            old="def znn_sentinel_pct() -> Nat:\n  13n",
            new="def znn_sentinel_pct() -> Nat:\n  14n",
            description="ZNN per-contract shares sum to 101% (50+24+14+13) creating unbacked ZNN",
        ),
        Mutant(
            name="qsr-shares-exceed-100pct",
            rel_path="model.bend",
            old="def qsr_stake_pct() -> Nat:\n  50n",
            new="def qsr_stake_pct() -> Nat:\n  51n",
            description="QSR per-contract shares sum to 101% (25+25+51) creating unbacked QSR",
        ),
        Mutant(
            name="pillar-per-mom-uses-ceil-div",
            rel_path="model.bend",
            old="def per_mom_div(pool: Nat, +m: Nat) -> Nat:\n  Nat.div(pool, m)",
            new="def per_mom_div(pool: Nat, +m: Nat) -> Nat:\n  Arith.ceil_div(pool, m)",
            description="PillarRewardPerMomentum uses ceiling division over-emitting past epoch pool",
        ),
        Mutant(
            name="delegation-locks-znn-balance",
            rel_path="model.bend",
            old="def delegate_keep_bal(b: Nat) -> Nat:\n  b",
            new="def delegate_keep_bal(b: Nat) -> Nat:\n  0n",
            description="Delegation zeroes/locks backer ZNN balance violating Zenon zero-lock delegation",
        ),
        Mutant(
            name="delegation-counts-undelegated-znn",
            rel_path="model.bend",
            old="def deleg_weight_when_none(b: Nat) -> Nat:\n  0n",
            new="def deleg_weight_when_none(b: Nat) -> Nat:\n  b",
            description="Pillar delegation weight erroneously includes undelegated ZNN balances",
        ),
        Mutant(
            name="undelegate-wipes-past-epoch-snapshot",
            rel_path="model.bend",
            old="def undelegate_preserves_snap() -> Bool:\n  True{}",
            new="def undelegate_preserves_snap() -> Bool:\n  False{}",
            description="Undelegate mutates already-captured 288-tick epoch delegation snapshot",
        ),
        Mutant(
            name="epoch-backer-avg-uses-ceil",
            rel_path="model.bend",
            old="def backer_avg_div(s: Nat, +n: Nat) -> Nat:\n  Nat.div(s, n)",
            new="def backer_avg_div(s: Nat, +n: Nat) -> Nat:\n  Arith.ceil_div(s, n)",
            description="Per-backer 288-tick epoch average uses ceiling division inflating total weight",
        ),
        Mutant(
            name="terms-effective-at-current-epoch",
            rel_path="model.bend",
            old="def terms_effective_epoch(cur_epoch: Nat) -> Nat:\n  1n+cur_epoch",
            new="def terms_effective_epoch(cur_epoch: Nat) -> Nat:\n  cur_epoch",
            description="EpochRewardTermsSpork sets effectiveEpoch = currentEpoch retroactively altering unsettled epoch",
        ),
        Mutant(
            name="terms-skips-baseline-at-zero",
            rel_path="model.bend",
            old="def terms_seed_baseline_enabled() -> Bool:\n  True{}",
            new="def terms_seed_baseline_enabled() -> Bool:\n  False{}",
            description="EpochRewardTermsSpork omits seeding old terms baseline at EffectiveEpoch = 0 on first update",
        ),
        Mutant(
            name="terms-prune-deletes-governing-record",
            rel_path="model.bend",
            old="def terms_prune_keep(eff: Nat, gov_eff: Nat) -> Bool:\n  Nat.is_le(gov_eff, eff)",
            new="def terms_prune_keep(eff: Nat, gov_eff: Nat) -> Bool:\n  Nat.is_lt(gov_eff, eff)",
            description="EpochRewardTermsSpork pruning deletes the governing record <= target instead of strictly older records",
        ),
        Mutant(
            name="terms-resolve-ignores-spork-uses-live",
            rel_path="model.bend",
            old="def terms_spork_resolve_enabled() -> Bool:\n  True{}",
            new="def terms_spork_resolve_enabled() -> Bool:\n  False{}",
            description="Pillar reward settlement ignores EpochRewardTermsSpork history and reads live pillarInfo terms",
        ),
        Mutant(
            name="terms-accepts-pct-over-100",
            rel_path="model.bend",
            old="def terms_max_pct() -> Nat:\n  100n",
            new="def terms_max_pct() -> Nat:\n  101n",
            description="Pillar terms validation accepts giveBlock/giveDelegate > 100%",
        ),
        Mutant(
            name="pillar-zero-expected-pays-block-reward",
            rel_path="model.bend",
            old="def pillar_zero_exp_guard() -> Bool:\n  True{}",
            new="def pillar_zero_exp_guard() -> Bool:\n  False{}",
            description="Pillar reward omits expectedBlockNum == 0 guard and pays BlockReward anyway",
        ),
        Mutant(
            name="pillar-zero-backer-burns-to-give",
            rel_path="model.bend",
            old="def zero_backer_fallback(tg: Nat) -> Nat:\n  tg",
            new="def zero_backer_fallback(tg: Nat) -> Nat:\n  0n",
            description="Pillar settlement burns toGive instead of crediting RewardWithdrawAddress when backersAmount == 0",
        ),
        Mutant(
            name="pillar-swaps-give-block-and-delegate",
            rel_path="model.bend",
            old="def pillar_to_give_num(br: Nat, dr: Nat, gb: Nat, gd: Nat) -> Nat:\n  Nat.add(Nat.mul(gb, br), Nat.mul(gd, dr))",
            new="def pillar_to_give_num(br: Nat, dr: Nat, gb: Nat, gd: Nat) -> Nat:\n  Nat.add(Nat.mul(gd, br), Nat.mul(gb, dr))",
            description="Pillar toGive formula swaps giveBlockRewardPercentage and giveDelegateRewardPercentage",
        ),
        Mutant(
            name="pillar-to-give-uses-ceil-div",
            rel_path="model.bend",
            old="def pillar_pct_div(num: Nat) -> Nat:\n  Nat.div(num, 100n)",
            new="def pillar_pct_div(num: Nat) -> Nat:\n  Arith.ceil_div(num, 100n)",
            description="Pillar toGive percentage split uses ceiling division instead of TruncDiv by 100",
        ),
        Mutant(
            name="pillar-backer-share-uses-ceil-div",
            rel_path="model.bend",
            old="def backer_share_div(num: Nat, +den: Nat) -> Nat:\n  Nat.div(num, den)",
            new="def backer_share_div(num: Nat, +den: Nat) -> Nat:\n  Arith.ceil_div(num, den)",
            description="Pillar backer share distribution uses ceiling division over-paying beyond toGive",
        ),
        Mutant(
            name="pillar-deleg-reward-skips-exp-division",
            rel_path="model.bend",
            old="def pillar_deleg_div_exp(num: Nat, exp_n: Nat) -> Nat:\n  Nat.div(num, exp_n)",
            new="def pillar_deleg_div_exp(num: Nat, exp_n: Nat) -> Nat:\n  num",
            description="Pillar DelegationReward omits division by expectedBlockNum inflating payout",
        ),
        Mutant(
            name="sentinel-90pct-uses-ge-not-gt",
            rel_path="model.bend",
            old="def sentinel_gt90_cmp(lhs: Nat, rhs: Nat) -> Bool:\n  Nat.is_lt(lhs, rhs)",
            new="def sentinel_gt90_cmp(lhs: Nat, rhs: Nat) -> Bool:\n  Nat.is_le(lhs, rhs)",
            description="Sentinel uptime check uses >= 90% (accepting 77,760s) instead of strict > 90% (77,761s)",
        ),
        Mutant(
            name="sentinel-ignores-start-lt-end",
            rel_path="model.bend",
            old="def sentinel_nonpos_result() -> Bool:\n  False{}",
            new="def sentinel_nonpos_result() -> Bool:\n  True{}",
            description="Sentinel uptime check marks non-positive interval (end <= start) eligible",
        ),
        Mutant(
            name="sentinel-share-uses-ceil-div",
            rel_path="model.bend",
            old="def sentinel_div(tot: Nat, +cnt: Nat) -> Nat:\n  Nat.div(tot, cnt)",
            new="def sentinel_div(tot: Nat, +cnt: Nat) -> Nat:\n  Arith.ceil_div(tot, cnt)",
            description="Sentinel equal-share distribution uses ceiling division over-emitting ZNN/QSR pools",
        ),
        Mutant(
            name="sentinel-allows-reregister-after-revoke",
            rel_path="model.bend",
            old="def sentinel_reject_existing(already_exists: Bool) -> Bool:\n  Bool.not(already_exists)",
            new="def sentinel_reject_existing(already_exists: Bool) -> Bool:\n  True{}",
            description="Sentinel.Register allows re-registration by an address with an existing revoked record",
        ),
        Mutant(
            name="stake-weight-offset-uses-10-not-9",
            rel_path="model.bend",
            old="def stake_base_offset() -> Nat:\n  9n",
            new="def stake_base_offset() -> Nat:\n  10n",
            description="Stake weightedAmount uses ((10 + months) * Amount) / 10 instead of ((9 + months) * Amount) / 10",
        ),
        Mutant(
            name="stake-share-uses-ceil-div",
            rel_path="model.bend",
            old="def stake_share_div(num: Nat, +den: Nat) -> Nat:\n  Nat.div(num, den)",
            new="def stake_share_div(num: Nat, +den: Nat) -> Nat:\n  Arith.ceil_div(num, den)",
            description="Stake QSR epoch distribution uses ceiling division over-emitting QSR pool",
        ),
        Mutant(
            name="stake-pre-dp-prunes-when-zero-sum",
            rel_path="model.bend",
            old="def stake_zero_sum_prune_gate(is_dp: Bool) -> Bool:\n  is_dp",
            new="def stake_zero_sum_prune_gate(is_dp: Bool) -> Bool:\n  True{}",
            description="Stake.Update prunes revoked entries when sum_w == 0 even pre-DynamicPlasmaSpork",
        ),
        Mutant(
            name="update-post-dp-ignores-50-cap",
            rel_path="model.bend",
            old="def dp_max_epochs_cap() -> Nat:\n  50n",
            new="def dp_max_epochs_cap() -> Nat:\n  100n",
            description="Post-DP Update() raises MaxRewardEpochsPerCall cap above 50 epochs per call",
        ),
        Mutant(
            name="update-epoch-skips-settle-delay",
            rel_path="model.bend",
            old="def epoch_due_cutoff(epoch_end_ts: Nat, settle_delay: Nat) -> Nat:\n  Nat.add(epoch_end_ts, settle_delay)",
            new="def epoch_due_cutoff(epoch_end_ts: Nat, settle_delay: Nat) -> Nat:\n  epoch_end_ts",
            description="checkAndPerformUpdateEpoch omits the 3600s settlement delay after epoch endTime",
        ),
        Mutant(
            name="collect-reward-allows-double-claim",
            rel_path="model.bend",
            old="def collect_deletes_deposit() -> Bool:\n  True{}",
            new="def collect_deletes_deposit() -> Bool:\n  False{}",
            description="CollectReward fails to delete [0x80] rewardDeposit allowing unbounded double claims",
        ),
        Mutant(
            name="add-reward-skips-zero-write",
            rel_path="model.bend",
            old="def add_reward_writes_zero_entry() -> Bool:\n  True{}",
            new="def add_reward_writes_zero_entry() -> Bool:\n  False{}",
            description="addReward skips persisting [0x80] entry when znn == 0 && qsr == 0 violating ABICommon spec",
        ),
        Mutant(
            name="add-reward-ignores-u256-overflow",
            rel_path="model.bend",
            old=(
                "def add_reward_u256_fits(+max_u256: Nat, dz: Nat, dq: Nat, hz: Nat, hq: Nat) -> Bool:\n"
                "  Bool.and(\n"
                "    Bool.and(Nat.is_le(dz, max_u256), Nat.is_le(dq, max_u256)),\n"
                "    Bool.and(Nat.is_le(hz, max_u256), Nat.is_le(hq, max_u256)))"
            ),
            new=(
                "def add_reward_u256_fits(+max_u256: Nat, dz: Nat, dq: Nat, hz: Nat, hq: Nat) -> Bool:\n"
                "  Bool.and(Nat.is_le(dz, max_u256), Nat.is_le(dq, max_u256))"
            ),
            description="PR #359 AddReward uint256 overflow guard skips history sum checks allowing partial/overflowing history writes",
        ),
    ],
    "escrow": [
        Mutant(
            name="htlc-unlock-allows-at-expiry",
            rel_path="model.bend",
            old="def htlc_unlock_window(now: Nat, expiry: Nat) -> Bool:\n  Nat.is_lt(now, expiry)",
            new="def htlc_unlock_window(now: Nat, expiry: Nat) -> Bool:\n  Nat.is_le(now, expiry)",
            description="HTLC Unlock permits now == expiry instead of strict now < expiry (overlapping reclaim window)",
        ),
        Mutant(
            name="htlc-unlock-keeps-entry",
            rel_path="model.bend",
            old="def htlc_unlock_should_delete() -> Bool:\n  True{}",
            new="def htlc_unlock_should_delete() -> Bool:\n  False{}",
            description="HTLC Unlock fails to delete [0x01] entry, allowing double-unlock",
        ),
        Mutant(
            name="htlc-unlock-pays-sender",
            rel_path="model.bend",
            old="def htlc_unlock_recipient(sender: Nat, taker: Nat) -> Nat:\n  taker",
            new="def htlc_unlock_recipient(sender: Nat, taker: Nat) -> Nat:\n  sender",
            description="HTLC Unlock pays caller/proxy instead of HashLocked taker",
        ),
        Mutant(
            name="htlc-proxy-default-denied",
            rel_path="model.bend",
            old="def htlc_proxy_default() -> Bool:\n  True{}",
            new="def htlc_proxy_default() -> Bool:\n  False{}",
            description="HTLC absent [0x02] proxy entry defaults to denied instead of allowed",
        ),
        Mutant(
            name="htlc-skips-post-dp-255-gate",
            rel_path="model.bend",
            old="def htlc_post_dp_len_ok(dp_active: Bool, plen: Nat) -> Bool:\n  Bool.or(Bool.not(dp_active), Nat.is_le(plen, 255n))",
            new="def htlc_post_dp_len_ok(dp_active: Bool, plen: Nat) -> Bool:\n  True{}",
            description="HTLC Unlock skips post-DP <= 255B preimage send gate",
        ),
        Mutant(
            name="htlc-reclaim-ignores-maker",
            rel_path="model.bend",
            old="def htlc_reclaim_maker_ok(sender: Nat, maker: Nat) -> Bool:\n  Nat.is_eq(sender, maker)",
            new="def htlc_reclaim_maker_ok(sender: Nat, maker: Nat) -> Bool:\n  True{}",
            description="HTLC Reclaim permits non-maker caller to reclaim entry",
        ),
        Mutant(
            name="htlc-skips-hashlock-check",
            rel_path="model.bend",
            old="def htlc_hash_matches(preimage_hash: Nat, hash_lock: Nat) -> Bool:\n  Nat.is_eq(preimage_hash, hash_lock)",
            new="def htlc_hash_matches(preimage_hash: Nat, hash_lock: Nat) -> Bool:\n  True{}",
            description="HTLC Unlock skips hash(preimage) == HashLock verification",
        ),
        Mutant(
            name="ptlc-allows-secp256k1-reclaim-lock",
            rel_path="model.bend",
            old="def ptlc_reclaim_point_type_ok(pt: Nat) -> Bool:\n  Nat.is_le(pt, 1n)",
            new="def ptlc_reclaim_point_type_ok(pt: Nat) -> Bool:\n  Nat.is_le(pt, 2n)",
            description="PTLC CreateWithReclaimLock permits forbidden Secp256k1Point (type 2) reclaim lock",
        ),
        Mutant(
            name="ptlc-allows-zero-dest-for-secp256k1",
            rel_path="model.bend",
            old="def ptlc_secp256k1_requires_dest() -> Bool:\n  True{}",
            new="def ptlc_secp256k1_requires_dest() -> Bool:\n  False{}",
            description="PTLC Create allows ZeroAddress open destination for Secp256k1Point locks",
        ),
        Mutant(
            name="ptlc-proxy-unlock-pays-sender",
            rel_path="model.bend",
            old="def ptlc_effective_dest(is_proxy: Bool, sender: Nat, dest: Nat) -> Nat:\n  pick_nat(is_proxy, dest, sender)",
            new="def ptlc_effective_dest(is_proxy: Bool, sender: Nat, dest: Nat) -> Nat:\n  sender",
            description="PTLC ProxyUnlock pays caller sender instead of explicit destination argument",
        ),
        Mutant(
            name="ptlc-reclaim-skips-lock-check",
            rel_path="model.bend",
            old="def ptlc_reclaim_must_have_no_lock(has_lock: Bool) -> Bool:\n  Bool.not(has_lock)",
            new="def ptlc_reclaim_must_have_no_lock(has_lock: Bool) -> Bool:\n  True{}",
            description="PTLC Reclaim bypasses [0x02] reclaim lock signature requirement",
        ),
        Mutant(
            name="ptlc-secp256k1-bad-scalar-wrong-err",
            rel_path="model.bend",
            old="def ptlc_scalar_err() -> EscrowErr:\n  EErrInvalidPointScalar{}",
            new="def ptlc_scalar_err() -> EscrowErr:\n  EErrInvalidPointSignature{}",
            description="PTLC Secp256k1 scalar failure returns ErrInvalidPointSignature instead of ErrInvalidPointScalar",
        ),
        Mutant(
            name="stake-cancel-post-dp-allows-second",
            rel_path="model.bend",
            old="def stake_post_dp_reject_revoked(dp_active: Bool, revoke_time: Nat) -> Bool:\n  Bool.and(dp_active, Nat.is_gt(revoke_time, 0n))",
            new="def stake_post_dp_reject_revoked(dp_active: Bool, revoke_time: Nat) -> Bool:\n  False{}",
            description="Post-DP Stake.Cancel fails to reject already-revoked entry with ErrStakeAlreadyRevoked",
        ),
        Mutant(
            name="stake-cancel-keeps-amount-nonzero",
            rel_path="model.bend",
            old="def stake_cancel_new_amount(old_amt: Nat) -> Nat:\n  0n",
            new="def stake_cancel_new_amount(old_amt: Nat) -> Nat:\n  old_amt",
            description="Stake.Cancel leaves entry amount non-zero, enabling double-payout on second cancel",
        ),
        Mutant(
            name="plasma-cancel-early-before-expiry",
            rel_path="model.bend",
            old="def plasma_cancel_due(frontier_h: Nat, exp_h: Nat) -> Bool:\n  Nat.is_le(exp_h, frontier_h)",
            new="def plasma_cancel_due(frontier_h: Nat, exp_h: Nat) -> Bool:\n  True{}",
            description="Plasma.CancelFuse ignores expirationHeight and allows premature cancellation",
        ),
        Mutant(
            name="vm-failed-call-skips-refund",
            rel_path="model.bend",
            old="def vm_rollback_refund_amount(sent_amt: Nat) -> Nat:\n  sent_amt",
            new="def vm_rollback_refund_amount(sent_amt: Nat) -> Nat:\n  0n",
            description="VM rollbackEmbedded drops caller refund on failed contract call (loses value)",
        ),
        Mutant(
            name="vm-descendant-depth-skips-limit",
            rel_path="model.bend",
            old="def vm_desc_depth_ok(desc_depth: Nat, max_depth: Nat) -> Bool:\n  Nat.is_le(desc_depth, max_depth)",
            new="def vm_desc_depth_ok(desc_depth: Nat, max_depth: Nat) -> Bool:\n  True{}",
            description="VM descendant depth guard skips MaxDescendantDepth bound instead of rolling back with ErrMaxDescendantDepth",
        ),
    ],
    "bridge_swap": [
        Mutant(
            name="swap-allows-double-claim",
            rel_path="model.bend",
            old="def swap_zero_on_claim() -> Bool:\n  True{}",
            new="def swap_zero_on_claim() -> Bool:\n  False{}",
            description="Swap.RetrieveAssets omits zeroing keyIdHash entry allowing unbounded double claims",
        ),
        Mutant(
            name="swap-decay-omits-plus-one",
            rel_path="model.bend",
            old="def swap_decay_tick_offset() -> Nat:\n  1n",
            new="def swap_decay_tick_offset() -> Nat:\n  0n",
            description="Swap.ApplyDecay computes (e - 90) / 30 instead of (e - 90 + 1) / 30 shifting decay 1 epoch late",
        ),
        Mutant(
            name="swap-decay-starts-at-epoch-0",
            rel_path="model.bend",
            old="def swap_decay_start_epoch() -> Nat:\n  90n",
            new="def swap_decay_start_epoch() -> Nat:\n  0n",
            description="Swap.ApplyDecay starts decaying at epoch 0 instead of epoch 90",
        ),
        Mutant(
            name="owned-wrap-burns-full-amount",
            rel_path="model.bend",
            old="def owned_wrap_burn_amt(amt: Nat, fee: Nat) -> Nat:\n  wrap_net_amount(amt, fee)",
            new="def owned_wrap_burn_amt(amt: Nat, fee: Nat) -> Nat:\n  amt",
            description="Owned Bridge.WrapToken burns full amount while still keeping fee (double-accounting fee)",
        ),
        Mutant(
            name="unowned-wrap-locks-net-only",
            rel_path="model.bend",
            old="def unowned_wrap_lock_amt(amt: Nat, fee: Nat) -> Nat:\n  amt",
            new="def unowned_wrap_lock_amt(amt: Nat, fee: Nat) -> Nat:\n  wrap_net_amount(amt, fee)",
            description="Unowned Bridge.WrapToken locks only amount - fee instead of full amount in contract balance",
        ),
        Mutant(
            name="wrap-net-skips-fee-deduction",
            rel_path="model.bend",
            old="def wrap_net_amount(amt: Nat, fee: Nat) -> Nat:\n  Nat.sub(amt, fee)",
            new="def wrap_net_amount(amt: Nat, fee: Nat) -> Nat:\n  amt",
            description="Bridge.WrapToken fails to deduct fee from net amount breaking fee + net == amount",
        ),
        Mutant(
            name="unwrap-ignores-log-index",
            rel_path="model.bend",
            old="def unwrap_key_eq(tx1: Nat, li1: Nat, tx2: Nat, li2: Nat) -> Bool:\n  Bool.and(Nat.is_eq(tx1, tx2), Nat.is_eq(li1, li2))",
            new="def unwrap_key_eq(tx1: Nat, li1: Nat, tx2: Nat, li2: Nat) -> Bool:\n  Nat.is_eq(tx1, tx2)",
            description="Bridge.UnwrapToken keys requests by txHash alone ignoring logIndex (colliding multi-log txs)",
        ),
        Mutant(
            name="redeem-skips-delay-check",
            rel_path="model.bend",
            old="def redeem_delay_ok(reg_h: Nat, delay: Nat, frontier_h: Nat) -> Bool:\n  Nat.is_le(Nat.add(reg_h, delay), frontier_h)",
            new="def redeem_delay_ok(reg_h: Nat, delay: Nat, frontier_h: Nat) -> Bool:\n  True{}",
            description="Bridge.Redeem skips frontierHeight - RegistrationHeight >= RedeemDelay enforcement",
        ),
        Mutant(
            name="redeem-allows-revoked",
            rel_path="model.bend",
            old="def redeem_unrevoked_ok(revoked: Bool) -> Bool:\n  Bool.not(revoked)",
            new="def redeem_unrevoked_ok(revoked: Bool) -> Bool:\n  True{}",
            description="Bridge.Redeem skips Revoked == 0 check allowing revoked unwrap requests to be redeemed",
        ),
        Mutant(
            name="redeem-allows-double-redeem",
            rel_path="model.bend",
            old="def redeem_mark_redeemed() -> Bool:\n  True{}",
            new="def redeem_mark_redeemed() -> Bool:\n  False{}",
            description="Bridge.Redeem fails to set Redeemed = 1 allowing repeated redemption of the same unwrap",
        ),
        Mutant(
            name="unhalt-cooldown-uses-le",
            rel_path="model.bend",
            old="def unhalt_cooldown_passed(unhalted_at: Nat, unhalt_dur: Nat, frontier_h: Nat) -> Bool:\n  Nat.is_lt(Nat.add(unhalted_at, unhalt_dur), frontier_h)",
            new="def unhalt_cooldown_passed(unhalted_at: Nat, unhalt_dur: Nat, frontier_h: Nat) -> Bool:\n  Nat.is_le(Nat.add(unhalted_at, unhalt_dur), frontier_h)",
            description="Bridge.CanPerformAction relaxes UnhaltedAt + UnhaltDuration < frontierHeight to <= (off-by-one)",
        ),
        Mutant(
            name="time-challenge-uses-le-not-lt",
            rel_path="model.bend",
            old="def time_challenge_due(start_h: Nat, delay: Nat, frontier_h: Nat) -> Bool:\n  Nat.is_lt(Nat.add(start_h, delay), frontier_h)",
            new="def time_challenge_due(start_h: Nat, delay: Nat, frontier_h: Nat) -> Bool:\n  Nat.is_le(Nat.add(start_h, delay), frontier_h)",
            description="TimeChallenge relaxes ChallengeStartHeight + delay < frontierHeight to <= executing 1 block early",
        ),
        Mutant(
            name="guardian-majority-uses-ge",
            rel_path="model.bend",
            old="def guardian_votes_exceed_half(votes: Nat, num_guardians: Nat) -> Bool:\n  Nat.is_lt(Nat.div(num_guardians, 2n), votes)",
            new="def guardian_votes_exceed_half(votes: Nat, num_guardians: Nat) -> Bool:\n  Nat.is_le(Nat.div(num_guardians, 2n), votes)",
            description="ProposeAdministrator relaxes strict majority votes > len(Guardians)/2 to >= allowing 50% ties",
        ),
        Mutant(
            name="liquidity-tuple-post-dp-uses-wrapped-sum",
            rel_path="model.bend",
            old="def tuple_validate_post_dp(+pcts: List<&2, Nat>, +bps: Nat, mod_cap: Nat) -> Bool:\n  Bool.and(all_le(pcts, bps), Nat.is_eq(sum_list(pcts), bps))",
            new="def tuple_validate_post_dp(+pcts: List<&2, Nat>, +bps: Nat, mod_cap: Nat) -> Bool:\n  tuple_validate_pre_dp(pcts, bps, mod_cap)",
            description="Post-DP Liquidity.SetTokenTuple uses pre-DP wrapping sum check instead of exact uint64 bps bounds",
        ),
        Mutant(
            name="legacy-liquidity-fixes-11th-epoch-skip",
            rel_path="model.bend",
            old="def legacy_liq_check_before_advance() -> Bool:\n  False{}",
            new="def legacy_liq_check_before_advance() -> Bool:\n  True{}",
            description="Legacy Liquidity.Update() checks len(result) >= 20 before advancing LastEpoch breaking historical 11th-epoch skip replay",
        ),
        Mutant(
            name="tc-not-due-uses-wrapped-sum",
            rel_path="model.bend",
            old="def tc_not_due_guarded(mod_w: Nat, fh: Nat, start_h: Nat, delay: Nat) -> Bool:\n  tc_not_due_safe(fh, start_h, delay)",
            new="def tc_not_due_guarded(mod_w: Nat, fh: Nat, start_h: Nat, delay: Nat) -> Bool:\n  tc_not_due_u64_wrap(mod_w, fh, start_h, delay)",
            description="PR #359 TimeChallenge uses wrapping start_h + delay comparison instead of overflow-safe subtraction check",
        ),
        Mutant(
            name="bridge-redeem-ignores-pair-addr",
            rel_path="model.bend",
            old="def bridge_redeem_pair_match(req_zts: Nat, req_addr: Nat, pair_zts: Nat, pair_addr: Nat) -> Bool:\n  Bool.and(Nat.is_eq(req_zts, pair_zts), Nat.is_eq(req_addr, pair_addr))",
            new="def bridge_redeem_pair_match(req_zts: Nat, req_addr: Nat, pair_zts: Nat, pair_addr: Nat) -> Bool:\n  Nat.is_eq(req_zts, pair_zts)",
            description="PR #359 Bridge.Redeem matches TokenPair by TokenStandard alone ignoring TokenAddress",
        ),
        Mutant(
            name="bridge-redeem-ignores-redeemable",
            rel_path="model.bend",
            old="def bridge_redeem_pair_check(req_zts: Nat, req_addr: Nat, pair_zts: Nat, pair_addr: Nat, redeemable: Bool) -> Bool:\n  Bool.and(bridge_redeem_pair_match(req_zts, req_addr, pair_zts, pair_addr), redeemable)",
            new="def bridge_redeem_pair_check(req_zts: Nat, req_addr: Nat, pair_zts: Nat, pair_addr: Nat, redeemable: Bool) -> Bool:\n  bridge_redeem_pair_match(req_zts, req_addr, pair_zts, pair_addr)",
            description="PR #359 Bridge.Redeem skips pair.Redeemable guard allowing redemption of non-redeemable token pairs",
        ),
    ],
    "sync_reorg": [
        Mutant(
            name="parallel-aborts-crypto-before-context",
            rel_path="model.bend",
            old="def stage4_check_context_first() -> Bool:\n  True{}",
            new="def stage4_check_context_first() -> Bool:\n  False{}",
            description="Stage-4 commit aborts on Stage-2 hash/sig/pow failure before Stage-4 context check breaking serial error precedence",
        ),
        Mutant(
            name="parallel-skips-pow-verdict",
            rel_path="model.bend",
            old="def stage4_consult_pow(ok: Bool) -> Bool:\n  ok",
            new="def stage4_consult_pow(ok: Bool) -> Bool:\n  True{}",
            description="Stage-4 commit ignores Stage-2 PoW pre-verification verdict accepting invalid-PoW items",
        ),
        Mutant(
            name="reorg-allows-depth-31",
            rel_path="model.bend",
            old="def max_side_chain_rollback() -> Nat:\n  30n",
            new="def max_side_chain_rollback() -> Nat:\n  31n",
            description="Side-chain rollback cap relaxed from 30 blocks to 31 blocks",
        ),
        Mutant(
            name="reorg-allows-equal-height",
            rel_path="model.bend",
            old="def reorg_strictly_longer(frontier: Nat, tail: Nat) -> Bool:\n  Nat.is_lt(frontier, tail)",
            new="def reorg_strictly_longer(frontier: Nat, tail: Nat) -> Bool:\n  Nat.is_le(frontier, tail)",
            description="Longest-chain reorg relaxes strict > frontierHeight to >= allowing equal-height chain churn",
        ),
        Mutant(
            name="reorg-failed-side-forgets-mempool-restore",
            rel_path="model.bend",
            old="def reorg_restore_mempool(orig_mp: List<&2, Nat>, cur_mp: List<&2, Nat>) -> List<&2, Nat>:\n  orig_mp",
            new="def reorg_restore_mempool(orig_mp: List<&2, Nat>, cur_mp: List<&2, Nat>) -> List<&2, Nat>:\n  cur_mp",
            description="Failed side-chain reorg restores canonical chain but forgets to restore AccountPool mempool",
        ),
        Mutant(
            name="reorg-failed-side-keeps-partial-chain",
            rel_path="model.bend",
            old="def reorg_restore_chain(orig_ch: List<&2, Nat>, cur_ch: List<&2, Nat>) -> List<&2, Nat>:\n  orig_ch",
            new="def reorg_restore_chain(orig_ch: List<&2, Nat>, cur_ch: List<&2, Nat>) -> List<&2, Nat>:\n  cur_ch",
            description="Failed side-chain reorg leaves partially applied side blocks on canonical chain instead of rolling back",
        ),
        Mutant(
            name="reorg-ignores-finality-watermark",
            rel_path="model.bend",
            old="def effective_reorg_cap(frontier: Nat, finalized: Nat) -> Nat:\n  nat_min(max_side_chain_rollback(), Nat.sub(frontier, finalized))",
            new="def effective_reorg_cap(frontier: Nat, finalized: Nat) -> Nat:\n  max_side_chain_rollback()",
            description="Side-chain reorg ignores FinalityWatermark allowing rollbacks past finalized height",
        ),
        Mutant(
            name="side-invalid-skips-origin-quarantine",
            rel_path="model.bend",
            old="def quarantine_add_origin(qs: List<&2, Nat>, peer: Nat) -> List<&2, Nat>:\n  peer <> qs",
            new="def quarantine_add_origin(qs: List<&2, Nat>, peer: Nat) -> List<&2, Nat>:\n  qs",
            description="Failed side-chain import fails to quarantine the offending origin peer",
        ),
        Mutant(
            name="batch-rejected-keeps-session-origin",
            rel_path="model.bend",
            old="def drop_session_origin(cs: List<&2, Nat>, peer: Nat) -> List<&2, Nat>:\n  nat_list_remove(cs, peer)",
            new="def drop_session_origin(cs: List<&2, Nat>, peer: Nat) -> List<&2, Nat>:\n  cs",
            description="Rejected sync batch fails to drop the attributed session origin peer",
        ),
    ],
    "selector_rpc": [
        Mutant(
            name="selector-users-before-contracts",
            rel_path="model.bend",
            old="def selector_contracts_first() -> Bool:\n  True{}",
            new="def selector_contracts_first() -> Bool:\n  False{}",
            description="ContentSelector packs Phase 2 user blocks before Phase 1 embedded contract blocks",
        ),
        Mutant(
            name="selector-splits-contract-batch",
            rel_path="model.bend",
            old="def contract_batch_atomic_only() -> Bool:\n  True{}",
            new="def contract_batch_atomic_only() -> Bool:\n  False{}",
            description="ContentSelector splits atomic [ContractSend..., ContractReceive] batches on budget overflow emitting parent without descendants",
        ),
        Mutant(
            name="selector-forgets-skipped-address",
            rel_path="model.bend",
            old="def record_skipped_addr(sk: List<&2, Nat>, addr: Nat) -> List<&2, Nat>:\n  addr <> sk",
            new="def record_skipped_addr(sk: List<&2, Nat>, addr: Nat) -> List<&2, Nat>:\n  sk",
            description="ContentSelector fails to record skippedAddresses after a rejected block allowing higher heights of the same address to break contiguity",
        ),
        Mutant(
            name="selector-ignores-wire-budget",
            rel_path="model.bend",
            old="def check_wire_budget(u: Usage, b: Budgets) -> Bool:\n  usage_within_wire(u, b)",
            new="def check_wire_budget(u: Usage, b: Budgets) -> Bool:\n  True{}",
            description="ContentSelector omits MaxDetailedMomentumWireSize budget check",
        ),
        Mutant(
            name="selector-ignores-plasma-budget",
            rel_path="model.bend",
            old="def check_plasma_budget(u: Usage, b: Budgets) -> Bool:\n  usage_within_plasma(u, b)",
            new="def check_plasma_budget(u: Usage, b: Budgets) -> Bool:\n  True{}",
            description="ContentSelector omits MaxUserPlasma budget check",
        ),
        Mutant(
            name="selector-tiebreak-uses-smaller-hash",
            rel_path="model.bend",
            old="def selector_hash_tiebreak(h_a: Nat, h_b: Nat) -> Bool:\n  Nat.is_lt(h_b, h_a)",
            new="def selector_hash_tiebreak(h_a: Nat, h_b: Nat) -> Bool:\n  Nat.is_lt(h_a, h_b)",
            description="ContentSelector uses AccountPool smaller-hash tie-breaker instead of ContentSelector larger-hash tie-breaker",
        ),
        Mutant(
            name="selector-ignores-contract-descendant-work",
            rel_path="model.bend",
            old="    case CBatch{_, _, _, pw, pp, ds, _}:\n      usage_add(descs_usage(ds), Use{pw, pp, 0n, 1n, 1n})",
            new="    case CBatch{_, _, _, pw, pp, ds, _}:\n      Use{pw, pp, 0n, 1n, 1n}",
            description="ContentSelector batch_usage omits DescSpec descendant wire/proto/block-count work when checking momentum caps",
        ),
    ],
}


def get_suite_mutants(suite: str) -> List[Mutant]:
    if suite not in MUTANTS:
        known = ", ".join(sorted(MUTANTS.keys()))
        raise KeyError(f"unknown suite '{suite}' (known: {known})")
    return MUTANTS[suite]


def get_mutant(suite: str, name: str) -> Mutant:
    for m in get_suite_mutants(suite):
        if m.name == name:
            return m
    raise KeyError(f"unknown mutant '{name}' in suite '{suite}'")


def last_nonempty_line(text: str) -> str:
    lines = [ln.strip() for ln in text.splitlines() if ln.strip()]
    return lines[-1] if lines else ""


def is_bool_true(line: str) -> bool:
    return line in ("True{}", "True")


def is_bool_false(line: str) -> bool:
    return line in ("False{}", "False")


def read_text(path: str) -> str:
    with open(path, "r", encoding="utf-8") as fh:
        return fh.read()


def cmd_list(suite: str) -> int:
    for m in get_suite_mutants(suite):
        print(m.name)
    return 0


def cmd_count(suite: str) -> int:
    print(len(get_suite_mutants(suite)))
    return 0


def cmd_apply(src_root: str, suite: str, mutant_name: str, dest_root: str) -> int:
    mutant = get_mutant(suite, mutant_name)
    src_bend = os.path.join(src_root, "test", "bend")
    src_common = os.path.join(src_bend, "common")
    src_suite = os.path.join(src_bend, suite)
    if not os.path.isdir(src_suite):
        print(f"mutants.py: suite directory not found: {src_suite}", file=sys.stderr)
        return 2

    dest_bend = os.path.join(dest_root, "test", "bend")
    os.makedirs(dest_bend, exist_ok=True)
    if os.path.isdir(src_common):
        shutil.copytree(src_common, os.path.join(dest_bend, "common"), dirs_exist_ok=True)
    shutil.copytree(src_suite, os.path.join(dest_bend, suite), dirs_exist_ok=True)

    target = os.path.join(dest_bend, suite, mutant.rel_path)
    if not os.path.isfile(target):
        print(f"mutants.py: target file not found: {target}", file=sys.stderr)
        return 2

    original = read_text(target)
    matches = original.count(mutant.old)
    if matches != 1:
        print(
            f"mutants.py: ERROR applying {suite}/{mutant.name}: "
            f"expected exactly 1 occurrence in {mutant.rel_path}, found {matches}",
            file=sys.stderr,
        )
        return 2

    mutated = original.replace(mutant.old, mutant.new, 1)
    if mutated == original:
        print(
            f"mutants.py: ERROR applying {suite}/{mutant.name}: replacement was a no-op",
            file=sys.stderr,
        )
        return 2

    with open(target, "w", encoding="utf-8") as fh:
        fh.write(mutated)
    return 0


def cmd_judge_baseline(suite: str, witness_rc: int, witness_out_path: str) -> int:
    out = read_text(witness_out_path)
    val = last_nonempty_line(out)
    if witness_rc != 0 or not is_bool_true(val):
        print(
            f"  [ERROR]  {suite} baseline witness.bend: rc={witness_rc}, output={val!r} (expected True{{}})",
            file=sys.stderr,
        )
        return 2
    print(f"  [ok]     {suite} baseline witness.bend: {val}")
    return 0


def judge_mutant(
    suite: str,
    mutant_name: str,
    baseline_rc: int,
    baseline_out: str,
    proof_rc: int,
    proof_out: str,
    witness_rc: int,
    witness_out: str,
) -> Tuple[str, str, int]:
    """Return (status, message, exit_code) where status in {'caught', 'MISSED', 'ERROR'}."""
    base_val = last_nonempty_line(baseline_out)
    if baseline_rc != 0 or not is_bool_true(base_val):
        return (
            "ERROR",
            f"baseline witness invalid (rc={baseline_rc}, out={base_val!r})",
            2,
        )

    proof_passed = (proof_rc == 0) or ("ALL PROOFS CHECK" in proof_out)
    proof_has_fail_banner = "SOME PROOFS FAIL" in proof_out

    wit_val = last_nonempty_line(witness_out)
    wit_flipped = (witness_rc == 0) and is_bool_false(wit_val)
    wit_still_true = (witness_rc == 0) and is_bool_true(wit_val)

    if proof_passed:
        if wit_flipped:
            return (
                "MISSED",
                "PROOF.bend --check-only STILL PASSED (laws missed mutant; witness flipped True->False)",
                1,
            )
        return (
            "MISSED",
            f"PROOF.bend --check-only STILL PASSED and witness={wit_val!r} (rc={witness_rc})",
            1,
        )

    if not proof_has_fail_banner:
        snippet = last_nonempty_line(proof_out)[:160]
        return (
            "ERROR",
            f"PROOF.bend failed without `SOME PROOFS FAIL` banner (rc={proof_rc}, tail={snippet!r})",
            2,
        )

    if wit_still_true:
        return (
            "MISSED",
            "PROOF.bend failed (`SOME PROOFS FAIL`) BUT witness.bend stayed True{} (mutant unwitnessed)",
            1,
        )

    if not wit_flipped:
        snippet = last_nonempty_line(witness_out)[:160]
        return (
            "ERROR",
            f"witness.bend did not evaluate cleanly to False{{}} (rc={witness_rc}, out={snippet!r})",
            2,
        )

    return (
        "caught",
        f"proof=SOME PROOFS FAIL, witness={base_val} -> {wit_val}",
        0,
    )


def main(argv: Optional[List[str]] = None) -> int:
    parser = argparse.ArgumentParser(
        description="Apply and judge witnessed Bend model mutants for go-zenon-v1."
    )
    parser.add_argument("--list", metavar="SUITE", help="List mutant names for SUITE")
    parser.add_argument("--list-suites", action="store_true", help="List registered suites")
    parser.add_argument("--count", metavar="SUITE", help="Print mutant count for SUITE")
    parser.add_argument(
        "--apply",
        nargs=3,
        metavar=("SUITE", "MUTANT", "DEST_ROOT"),
        help="Copy test/bend/{common,SUITE} into DEST_ROOT and apply MUTANT",
    )
    parser.add_argument(
        "--src-root",
        default=".",
        help="Repository root containing test/bend (default: .)",
    )
    parser.add_argument(
        "--judge-baseline",
        action="store_true",
        help="Verify baseline unmutated witness.bend outputs True{}",
    )
    parser.add_argument(
        "--judge",
        action="store_true",
        help="Judge a mutant given baseline witness, mutated proof, and mutated witness outputs",
    )
    parser.add_argument("--suite", default=None)
    parser.add_argument("--mutant", default=None)
    parser.add_argument("--baseline-witness-rc", type=int, default=0)
    parser.add_argument("--baseline-witness-out", default=None)
    parser.add_argument("--proof-rc", type=int, default=None)
    parser.add_argument("--proof-out", default=None)
    parser.add_argument("--witness-rc", type=int, default=None)
    parser.add_argument("--witness-out", default=None)

    args = parser.parse_args(argv)

    if args.list_suites:
        for s in sorted(MUTANTS.keys()):
            print(s)
        return 0

    if args.list:
        return cmd_list(args.list)

    if args.count:
        return cmd_count(args.count)

    if args.apply:
        suite, mutant_name, dest_root = args.apply
        return cmd_apply(args.src_root, suite, mutant_name, dest_root)

    if args.judge_baseline:
        if not args.suite or args.witness_rc is None or not args.witness_out:
            parser.error("--judge-baseline requires --suite, --witness-rc, and --witness-out")
        return cmd_judge_baseline(args.suite, args.witness_rc, args.witness_out)

    if args.judge:
        required = (
            args.suite,
            args.mutant,
            args.baseline_witness_out,
            args.proof_rc,
            args.proof_out,
            args.witness_rc,
            args.witness_out,
        )
        if any(v is None for v in required):
            parser.error(
                "--judge requires --suite, --mutant, --baseline-witness-rc, "
                "--baseline-witness-out, --proof-rc, --proof-out, --witness-rc, --witness-out"
            )
        status, msg, rc = judge_mutant(
            suite=args.suite,
            mutant_name=args.mutant,
            baseline_rc=args.baseline_witness_rc,
            baseline_out=read_text(args.baseline_witness_out),
            proof_rc=args.proof_rc,
            proof_out=read_text(args.proof_out),
            witness_rc=args.witness_rc,
            witness_out=read_text(args.witness_out),
        )
        tag = f"[{status}]".ljust(8)
        stream = sys.stdout if rc == 0 else sys.stderr
        print(f"  {tag} {args.suite}/{args.mutant}: {msg}", file=stream)
        return rc

    parser.print_help()
    return 2


if __name__ == "__main__":
    sys.exit(main())
