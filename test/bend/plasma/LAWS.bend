import Base
import ../common/arith.bend as Arith
import ./model.bend as M

# Phase 2 (`test/bend/plasma/`) — 24 open universal non-vacuous laws
# covering spec/09 §3.3, spec/04 §1.1-1.2, spec/05 §1.2, spec/06 §2 & §7, and
# spec/08 §2.3. Proven constructively in PROOF.bend with strict structural termination.

# =============================================================================
# Section 1: QSR Fusion Conservation, Preconditions, Expiration & Caps (Laws 1-5)
# =============================================================================

# Law 1: Fuse strictly conserves total QSR (vault + sum of all wallets) and preserves unique wallets.
law fuse_conserves_total_qsr:
  for +cfg: M.FuseCfg
  for +cur_h: Nat
  for +st: M.FuseState
  for +id: Nat
  for +owner: Nat
  for +benef: Nat
  for +amt: Nat
  for hnd: {M.wallet_no_dups(M.fs_wallets(st)) == True{} : Bool}
  {M.total_qsr(M.fres_state(M.fuse(cfg, cur_h, st, id, owner, benef, amt))) == M.total_qsr(st) : Nat}
  & {M.wallet_no_dups(M.fs_wallets(M.fres_state(M.fuse(cfg, cur_h, st, id, owner, benef, amt)))) == True{} : Bool}

# Law 2: CancelFuse strictly conserves total QSR (vault + sum of all wallets) and preserves unique wallets.
law cancel_fuse_conserves_total_qsr:
  for +cur_h: Nat
  for +st: M.FuseState
  for +caller: Nat
  for +id: Nat
  for hnd: {M.wallet_no_dups(M.fs_wallets(st)) == True{} : Bool}
  {M.total_qsr(M.fres_state(M.cancel_fuse(cur_h, st, caller, id))) == M.total_qsr(st) : Nat}
  & {M.wallet_no_dups(M.fs_wallets(M.fres_state(M.cancel_fuse(cur_h, st, caller, id)))) == True{} : Bool}

# Law 3: Fuse succeeds iff (uc > 0 && min_a <= amt && amt % uc == 0 && amt <= wallet && !entries_has_id);
# on refusal state is unchanged; on acceptance records exact expirationHeight == cur_h + exp_d and credits beneficiary fused sum.
law fuse_preconditions_iff_and_effects:
  for +uc: Nat
  for +min_a: Nat
  for +ppu: Nat
  for +max_u: Nat
  for +exp_d: Nat
  for +cur_h: Nat
  for +st: M.FuseState
  for +id: Nat
  for +owner: Nat
  for +benef: Nat
  for +amt: Nat
  {M.fres_ok(M.fuse(M.FCfg{uc, min_a, ppu, max_u, exp_d}, cur_h, st, id, owner, benef, amt)) ==
   Bool.and(Nat.is_gt(uc, 0n),
     Bool.and(Nat.is_le(min_a, amt),
       Bool.and(Nat.is_eq(Nat.mod(amt, uc), 0n),
         Bool.and(Nat.is_le(amt, M.wallet_get(M.fs_wallets(st), owner)),
                  Bool.not(M.entries_has_id(M.fs_entries(st), id)))))) : Bool}
  & ({M.fres_ok(M.fuse(M.FCfg{uc, min_a, ppu, max_u, exp_d}, cur_h, st, id, owner, benef, amt)) == False{} : Bool} ->
     {M.fres_state(M.fuse(M.FCfg{uc, min_a, ppu, max_u, exp_d}, cur_h, st, id, owner, benef, amt)) == st : M.FuseState})
  & ({M.fres_ok(M.fuse(M.FCfg{uc, min_a, ppu, max_u, exp_d}, cur_h, st, id, owner, benef, amt)) == True{} : Bool} ->
     ({M.entries_get(M.fs_entries(M.fres_state(M.fuse(M.FCfg{uc, min_a, ppu, max_u, exp_d}, cur_h, st, id, owner, benef, amt))), id) ==
       Some{M.FE{id, owner, benef, amt, Nat.add(cur_h, exp_d)}} : Maybe<&2, M.FusionEntry>}
      & {M.beneficiary_fused(M.fs_entries(M.fres_state(M.fuse(M.FCfg{uc, min_a, ppu, max_u, exp_d}, cur_h, st, id, owner, benef, amt))), benef) ==
         Nat.add(amt, M.beneficiary_fused(M.fs_entries(st), benef)) : Nat}))

# Law 4: For an existing fusion entry, CancelFuse succeeds iff (caller == owner && ex <= cur_h && am <= vault);
# refused with unchanged state when cur_h < ex or caller != owner (or am > vault);
# on acceptance removes entry, refunds owner wallet, and debits vault.
law cancel_fuse_preconditions_iff_and_refund:
  for +cur_h: Nat
  for +st: M.FuseState
  for +caller: Nat
  for +id: Nat
  for +ow: Nat
  for +bn: Nat
  for +am: Nat
  for +ex: Nat
  for hget: {M.entries_get(M.fs_entries(st), id) == Some{M.FE{id, ow, bn, am, ex}} : Maybe<&2, M.FusionEntry>}
  {M.fres_ok(M.cancel_fuse(cur_h, st, caller, id)) ==
   Bool.and(Nat.is_eq(caller, ow), Bool.and(Nat.is_le(ex, cur_h), Nat.is_le(am, M.fs_vault(st)))) : Bool}
  & ({M.fres_ok(M.cancel_fuse(cur_h, st, caller, id)) == False{} : Bool} ->
     {M.fres_state(M.cancel_fuse(cur_h, st, caller, id)) == st : M.FuseState})
  & ({M.fres_ok(M.cancel_fuse(cur_h, st, caller, id)) == True{} : Bool} ->
     ({M.entries_has_id(M.fs_entries(M.fres_state(M.cancel_fuse(cur_h, st, caller, id))), id) == False{} : Bool}
      & {M.wallet_get(M.fs_wallets(M.fres_state(M.cancel_fuse(cur_h, st, caller, id))), ow) ==
         Nat.add(M.wallet_get(M.fs_wallets(st), ow), am) : Nat}
      & {M.fs_vault(M.fres_state(M.cancel_fuse(cur_h, st, caller, id))) == Nat.sub(M.fs_vault(st), am) : Nat}))

# Law 5: Fused plasma is bounded by MaxFusionUnits * PlasmaPerFusionUnit and saturates at the cap.
law fused_plasma_bounded_by_max_cap:
  for +uc: Nat
  for +min_a: Nat
  for +ppu: Nat
  for +max_u: Nat
  for +exp_d: Nat
  for +fused_qsr: Nat
  {Nat.is_le(
     M.fused_plasma_for(M.FCfg{uc, min_a, ppu, max_u, exp_d}, fused_qsr),
     Nat.mul(max_u, ppu)) == True{} : Bool}
  & ({Nat.is_le(max_u, Nat.div(fused_qsr, uc)) == True{} : Bool} ->
     {M.fused_plasma_for(M.FCfg{uc, min_a, ppu, max_u, exp_d}, fused_qsr) == Nat.mul(max_u, ppu) : Nat})

# =============================================================================
# Section 2: Submit -> Pending -> Tick vs Stateless Confirm & Release Accounting (Laws 6-9)
# =============================================================================

# Law 6: Submit succeeds iff used + pending + fused <= cap; tracks pending on accept and leaves state unchanged on refuse.
law submit_plasma_cap_iff:
  for +cap: Nat
  for +used: Nat
  for +pending: Nat
  for +fused: Nat
  {M.sres_ok(M.submit_plasma(M.AP{cap, used, pending}, fused)) ==
   Nat.is_le(Nat.add(used, Nat.add(pending, fused)), cap) : Bool}
  & ({M.sres_ok(M.submit_plasma(M.AP{cap, used, pending}, fused)) == True{} : Bool} ->
     {M.sres_acct(M.submit_plasma(M.AP{cap, used, pending}, fused)) == M.AP{cap, used, Nat.add(pending, fused)} : M.AcctPlasma})
  & ({M.sres_ok(M.submit_plasma(M.AP{cap, used, pending}, fused)) == False{} : Bool} ->
     {M.sres_acct(M.submit_plasma(M.AP{cap, used, pending}, fused)) == M.AP{cap, used, pending} : M.AcctPlasma})

# Law 7: Stateless Confirm depends only on (cap, used, fused) and is completely independent of mempool pending.
law stateless_confirm_independent_of_pending:
  for +cap: Nat
  for +used: Nat
  for +p1: Nat
  for +p2: Nat
  for +fused: Nat
  {M.sres_ok(M.confirm_stateless(M.AP{cap, used, p1}, fused)) ==
   M.sres_ok(M.confirm_stateless(M.AP{cap, used, p2}, fused)) : Bool}
  & {M.ap_used(M.sres_acct(M.confirm_stateless(M.AP{cap, used, p1}, fused))) ==
     M.ap_used(M.sres_acct(M.confirm_stateless(M.AP{cap, used, p2}, fused))) : Nat}

# Law 8: Tick promotion transfers min(confirmed, pending) from pending to used, conserving (used + pending).
law tick_promotes_only_confirmed_pending:
  for +cap: Nat
  for +used: Nat
  for +pending: Nat
  for +confirmed: Nat
  {Nat.add(
     M.ap_used(M.tick_promote(M.AP{cap, used, pending}, confirmed)),
     M.ap_pending(M.tick_promote(M.AP{cap, used, pending}, confirmed))) ==
   Nat.add(used, pending) : Nat}
  & {M.ap_used(M.tick_promote(M.AP{cap, used, pending}, confirmed)) ==
     Nat.add(used, M.nat_min(confirmed, pending)) : Nat}

# Law 9: ContentSelector releases `used` strictly equal to the sum of confirmed/selected blocks (0 for skipped).
law release_used_only_for_confirmed:
  for +cs: List<&2, M.SelCand>
  for +skipped: List<&2, Nat>
  for +budget: Nat
  {M.sout_released(M.select_blocks(cs, skipped, budget)) ==
   M.sum_cand_fused(M.sout_selected(M.select_blocks(cs, skipped, budget))) : Nat}

# =============================================================================
# Section 3: PR #346 Unsigned PoW, Legacy Signed Target & PoWPlasma (Laws 10-13)
# =============================================================================

# Law 10: Unsigned PoW target is 0 at D in {0, 1}, monotone non-decreasing in D, and strictly below mod_w for 0 < mod_w and d <= mod_w.
law pow_unsigned_characterization:
  for +mod_w: Nat
  for +d1: Nat
  for +d2: Nat
  {M.pow_target_unsigned(mod_w, 0n) == 0n : Nat}
  & {M.pow_target_unsigned(mod_w, 1n) == 0n : Nat}
  & ({Nat.is_le(d1, d2) == True{} : Bool} ->
     {Nat.is_le(M.pow_target_unsigned(mod_w, d1), M.pow_target_unsigned(mod_w, d2)) == True{} : Bool})
  & ({Nat.is_lt(0n, mod_w) == True{} : Bool} ->
     {Nat.is_le(d1, mod_w) == True{} : Bool} ->
     {Nat.is_lt(M.pow_target_unsigned(mod_w, d1), mod_w) == True{} : Bool})

# Law 11: PR #346 legacy signed target matches unsigned target for d < half_w,
# equals (2*half_w) / (2*half_w - d) for half_w <= d <= 2*half_w - 2, and equals 0 at d == 2*half_w - 1.
law pow_legacy_signed_target_spec:
  for +half_w: Nat
  for +d: Nat
  ({Nat.is_lt(d, half_w) == True{} : Bool} ->
   {M.pow_target_legacy(half_w, d) == M.pow_target_unsigned(Nat.add(half_w, half_w), d) : Nat})
  & ({Nat.is_le(half_w, d) == True{} : Bool} ->
     {Nat.is_le(2n, Nat.sub(Nat.add(half_w, half_w), d)) == True{} : Bool} ->
     {M.pow_target_legacy(half_w, d) == Nat.div(Nat.add(half_w, half_w), Nat.sub(Nat.add(half_w, half_w), d)) : Nat})
  & ({Nat.is_le(half_w, d) == True{} : Bool} ->
     {Nat.sub(Nat.add(half_w, half_w), d) == 1n : Nat} ->
     {M.pow_target_legacy(half_w, d) == 0n : Nat})

# Law 12: Strict PoW (mempool/mining) and post-DP always use unsigned target; D=0 accepts any nonce.
law pow_check_strict_and_post_dp_always_unsigned:
  for +is_dp: Bool
  for +strict_pow: Bool
  for +half_w: Nat
  for +dp: Nat
  for +v: Nat
  {M.pow_check(strict_pow, is_dp, half_w, 0n, v) == True{} : Bool}
  & {M.pow_check(True{}, is_dp, half_w, 1n+dp, v) ==
     Nat.is_le(M.pow_target_unsigned(Nat.add(half_w, half_w), 1n+dp), v) : Bool}
  & {M.pow_check(strict_pow, True{}, half_w, 1n+dp, v) ==
     Nat.is_le(M.pow_target_unsigned(Nat.add(half_w, half_w), 1n+dp), v) : Bool}

# Law 13: PoWPlasma is monotone in difficulty and bounded above by max_pow.
law pow_plasma_capped_and_monotone:
  for +d1: Nat
  for +d2: Nat
  for +dpp: Nat
  for +max_pow: Nat
  for hle: {Nat.is_le(d1, d2) == True{} : Bool}
  {Nat.is_le(M.pow_plasma(d1, 1n+dpp, max_pow), M.pow_plasma(d2, 1n+dpp, max_pow)) == True{} : Bool}
  & {Nat.is_le(M.pow_plasma(d2, 1n+dpp, max_pow), max_pow) == True{} : Bool}

# =============================================================================
# Section 4: ComputeBasePlasma, ValidPrice & HigherPrice (Laws 14-18)
# =============================================================================

# Law 14: Complete ComputeBasePlasma specification: embedded -> (0,0), pure fused -> (B,0), pure PoW -> (0,B),
# exact non-embedded conservation B_F + B_W == B, mixed zero-denominator fallback -> (0,B),
# and mixed Euclidean floor bounds for f = F*P_W, p = W*P_F whenever f + p > 0.
law compute_base_plasma_spec:
  for +base: Nat
  for +fused: Nat
  for +diff: Nat
  for +pow_p: Nat
  for +pf: Nat
  for +pw: Nat
  {M.compute_base_plasma(True{}, base, fused, diff, pow_p, pf, pw) == M.BS{0n, 0n} : M.BaseSplit}
  & {M.compute_base_plasma(False{}, base, fused, 0n, pow_p, pf, pw) == M.BS{base, 0n} : M.BaseSplit}
  & ({Nat.is_lt(0n, diff) == True{} : Bool} ->
     {M.compute_base_plasma(False{}, base, 0n, diff, pow_p, pf, pw) == M.BS{0n, base} : M.BaseSplit})
  & {Nat.add(
       M.bs_bf(M.compute_base_plasma(False{}, base, fused, diff, pow_p, pf, pw)),
       M.bs_bw(M.compute_base_plasma(False{}, base, fused, diff, pow_p, pf, pw))) == base : Nat}
  & ({Nat.is_lt(0n, fused) == True{} : Bool} ->
     {Nat.is_lt(0n, diff) == True{} : Bool} ->
     {Nat.add(Nat.mul(fused, pw), Nat.mul(pow_p, pf)) == 0n : Nat} ->
     {M.compute_base_plasma(False{}, base, fused, diff, pow_p, pf, pw) == M.BS{0n, base} : M.BaseSplit})
  & ({Nat.is_lt(0n, fused) == True{} : Bool} ->
     {Nat.is_lt(0n, diff) == True{} : Bool} ->
     {Nat.is_lt(0n, Nat.add(Nat.mul(fused, pw), Nat.mul(pow_p, pf))) == True{} : Bool} ->
     ({Nat.is_le(
         Nat.mul(M.bs_bf(M.compute_base_plasma(False{}, base, fused, diff, pow_p, pf, pw)),
                 Nat.add(Nat.mul(fused, pw), Nat.mul(pow_p, pf))),
         Nat.mul(Nat.mul(fused, pw), base)) == True{} : Bool}
      & {Nat.is_lt(
           Nat.mul(Nat.mul(fused, pw), base),
           Nat.mul(1n+M.bs_bf(M.compute_base_plasma(False{}, base, fused, diff, pow_p, pf, pw)),
                   Nat.add(Nat.mul(fused, pw), Nat.mul(pow_p, pf)))) == True{} : Bool}))

# Law 15: ValidPrice is jointly monotone non-decreasing in FusedPlasma and PoWPlasma.
law valid_price_monotone:
  for +base: Nat
  for +f1: Nat
  for +f2: Nat
  for +w1: Nat
  for +w2: Nat
  for +pf: Nat
  for +pw: Nat
  for +scale_b: Nat
  for +scale_p: Nat
  for hf: {Nat.is_le(f1, f2) == True{} : Bool}
  for hw: {Nat.is_le(w1, w2) == True{} : Bool}
  for hok: {M.valid_price(base, f1, w1, pf, pw, scale_b, scale_p) == True{} : Bool}
  {M.valid_price(base, f2, w2, pf, pw, scale_b, scale_p) == True{} : Bool}

# Law 16: ValidPrice truncates (scale_b * pf / scale_p) BEFORE multiplying by (pw * base), and accepts exact equality.
law valid_price_uses_pre_mul_truncation:
  for +base: Nat
  for +fused: Nat
  for +pow_p: Nat
  for +pf: Nat
  for +pw: Nat
  for +scale_b: Nat
  for +scale_p: Nat
  for heq: {Nat.mul(M.price_value(fused, pow_p, pf, pw), scale_b) ==
            Nat.mul(Nat.div(Nat.mul(scale_b, pf), scale_p), Nat.mul(pw, base)) : Nat}
  {M.valid_price(base, fused, pow_p, pf, pw, scale_b, scale_p) == True{} : Bool}

# Law 17: HigherPrice is a strict order: irreflexive (same == PriceSame), antisymmetric (Higher <-> Worse),
# and strictly transitive whenever middle base plasma b_b > 0.
law higher_price_strict_order:
  for +pv_a: Nat
  for +b_a: Nat
  for +pv_b: Nat
  for +b_b: Nat
  for +pv_c: Nat
  for +b_c: Nat
  {M.higher_price(pv_a, b_a, pv_a, b_a) == M.PriceSame{} : M.PriceCmp}
  & ({M.higher_price(pv_a, b_a, pv_b, b_b) == M.PriceHigher{} : M.PriceCmp} ->
     {M.higher_price(pv_b, b_b, pv_a, b_a) == M.PriceWorse{} : M.PriceCmp})
  & ({Nat.is_lt(0n, b_b) == True{} : Bool} ->
     {M.higher_price(pv_a, b_a, pv_b, b_b) == M.PriceHigher{} : M.PriceCmp} ->
     {M.higher_price(pv_b, b_b, pv_c, b_c) == M.PriceHigher{} : M.PriceCmp} ->
     {M.higher_price(pv_a, b_a, pv_c, b_c) == M.PriceHigher{} : M.PriceCmp})

# Law 18: HigherPrice compares exact cross-multiplied ratios and is invariant under positive common scaling.
law higher_price_ratio_exact_and_scale_invariant:
  for +pv_a: Nat
  for +b_a: Nat
  for +pv_b: Nat
  for +b_b: Nat
  for +kp: Nat
  ({Nat.is_lt(Nat.mul(pv_b, b_a), Nat.mul(pv_a, b_b)) == True{} : Bool} ->
   {M.higher_price(pv_a, b_a, pv_b, b_b) == M.PriceHigher{} : M.PriceCmp})
  & {M.higher_price(Nat.mul(1n+kp, pv_a), Nat.mul(1n+kp, b_a), pv_b, b_b) ==
     M.higher_price(pv_a, b_a, pv_b, b_b) : M.PriceCmp}

# =============================================================================
# Section 5: Euclidean NextResourcePrice Control Law (Laws 19-21)
# =============================================================================

# Law 19: NextResourcePrice bounds and directional control law:
# exact-target no-op, MinResourcePrice floor (when p >= min_price), step-up upper bound
# max(min_price, P_max) (and >= p when p <= P_max), step-down bounds (lower max(min_price, P_min)
# when P_min <= P_max; upper <= p when p >= min_price and P_min <= p), and strict Euclidean
# FloorDiv decrease (< p) when denom > 0, min_price < p, and P_min < p.
law next_price_bounds_and_direction:
  for +p: Nat
  for +u: Nat
  for +t: Nat
  for +max_pct: Nat
  for +denom: Nat
  for +min_price: Nat
  ({u == t : Nat} ->
   {M.next_resource_price(p, u, t, max_pct, denom, min_price) == p : Nat})
  & ({Nat.is_le(min_price, p) == True{} : Bool} ->
     {Nat.is_le(min_price, M.next_resource_price(p, u, t, max_pct, denom, min_price)) == True{} : Bool})
  & ({Nat.is_lt(t, u) == True{} : Bool} ->
     ({Nat.is_le(
         M.next_resource_price(p, u, t, max_pct, denom, min_price),
         M.nat_max(min_price, M.next_price_pmax(p, max_pct))) == True{} : Bool}
      & ({Nat.is_le(p, M.next_price_pmax(p, max_pct)) == True{} : Bool} ->
         {Nat.is_le(p, M.next_resource_price(p, u, t, max_pct, denom, min_price)) == True{} : Bool})))
  & ({Nat.is_lt(u, t) == True{} : Bool} ->
     (({Nat.is_le(M.next_price_pmin(p, max_pct), M.next_price_pmax(p, max_pct)) == True{} : Bool} ->
       {Nat.is_le(
          M.nat_max(min_price, M.next_price_pmin(p, max_pct)),
          M.next_resource_price(p, u, t, max_pct, denom, min_price)) == True{} : Bool})
      & ({Nat.is_le(min_price, p) == True{} : Bool} ->
         {Nat.is_le(M.next_price_pmin(p, max_pct), p) == True{} : Bool} ->
         {Nat.is_le(M.next_resource_price(p, u, t, max_pct, denom, min_price), p) == True{} : Bool})
      & ({Nat.is_lt(0n, denom) == True{} : Bool} ->
         {Nat.is_lt(min_price, p) == True{} : Bool} ->
         {Nat.is_lt(M.next_price_pmin(p, max_pct), p) == True{} : Bool} ->
         {Nat.is_lt(M.next_resource_price(p, u, t, max_pct, denom, min_price), p) == True{} : Bool})))

# Law 20: Exact Euclidean FloorDiv step-down identity via double ceil_div.
law next_price_exact_step_down_formula:
  for +pp: Nat
  for +u: Nat
  for +tp: Nat
  for +dp: Nat
  for hlt: {Nat.is_lt(u, 1n+tp) == True{} : Bool}
  {M.next_price_compute_p1(False{}, 1n+pp, u, 1n+tp, 1n+dp) ==
   Nat.sub(1n+pp, Arith.ceil_div(Arith.ceil_div(Nat.mul(Nat.sub(1n+tp, u), 1n+pp), 1n+tp), 1n+dp)) : Nat}

# Law 21: On step-up (T < u1 <= u2), NextResourcePrice is monotone non-decreasing in usage.
law next_price_step_up_monotone_in_usage:
  for +p: Nat
  for +u1: Nat
  for +u2: Nat
  for +tp: Nat
  for +max_pct: Nat
  for +dp: Nat
  for +min_price: Nat
  for h1: {Nat.is_lt(1n+tp, u1) == True{} : Bool}
  for h12: {Nat.is_le(u1, u2) == True{} : Bool}
  {Nat.is_le(
     M.next_resource_price(p, u1, 1n+tp, max_pct, 1n+dp, min_price),
     M.next_resource_price(p, u2, 1n+tp, max_pct, 1n+dp, min_price)) == True{} : Bool}

# =============================================================================
# Section 6: DynamicPlasmaSpork Gates & PlasmaVariables (Laws 22-24)
# =============================================================================

# Law 22: Spork activation predicate exact iff (activated && 2 <= h && eh <= h)
# and activation of an unactivated spork succeeds with exact enforcementHeight == cur_h + 6.
law spork_activation_iff_and_delay:
  for +h: Nat
  for +act: Bool
  for +eh: Nat
  for +cur_h: Nat
  {M.is_spork_active(h, M.Spork{act, eh}) ==
   Bool.and(act, Bool.and(Nat.is_le(2n, h), Nat.is_le(eh, h))) : Bool}
  & {M.ares_ok(M.activate_spork(cur_h, M.Spork{False{}, eh})) == True{} : Bool}
  & {M.ares_rec(M.activate_spork(cur_h, M.Spork{False{}, eh})) == M.Spork{True{}, Nat.add(cur_h, 6n)} : M.SporkRecord}

# Law 23: Spork activation is strictly irreversible (re-activation is refused and preserves enforcementHeight).
law spork_activation_irreversible:
  for +cur_h: Nat
  for +eh: Nat
  {M.ares_ok(M.activate_spork(cur_h, M.Spork{True{}, eh})) == False{} : Bool}
  & {M.ares_rec(M.activate_spork(cur_h, M.Spork{True{}, eh})) == M.Spork{True{}, eh} : M.SporkRecord}

# Law 24: Valid PlasmaVariables enforce FusedPlasmaTarget + PowPlasmaTarget <= MaxBasePlasmaInMomentum & bounds.
law plasma_vars_valid_implies_target_sum_le_max_base:
  for +min_mb: Nat
  for +max_mb: Nat
  for +mb: Nat
  for +ft: Nat
  for +pt: Nat
  for +mp: Nat
  for +dn: Nat
  for hok: {M.plasma_vars_valid(min_mb, max_mb, mb, ft, pt, mp, dn) == True{} : Bool}
  {Nat.is_le(Nat.add(ft, pt), mb) == True{} : Bool}
  & {Nat.is_le(1n, ft) == True{} : Bool}
  & {Nat.is_le(1n, pt) == True{} : Bool}
  & {Nat.is_le(mp, 100n) == True{} : Bool}
  & {Nat.is_le(dn, 100n) == True{} : Bool}
