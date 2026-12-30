import Base
import ../common/arith.bend as Arith
import ./model.bend as M

# Phase 5A (`escrow` — spec/09 §3.6 #1) open universal formal laws.
# 18 non-vacuous universal `law` theorems proved constructively in PROOF.bend
# (zero @unsafe, zero ?TODO, passing both --check-only and Lean 4.34.0 --verdict).

# =============================================================================
# Group 1: Global Vault Conservation, Window Disjointness, VM Rollback,
#          Bounded Descendant Depth, Maker Auth & Unified Pay-Once (1-6)
# =============================================================================

# Law 1: Global single-step & multi-step value conservation and vault-entries consistency across all 11 escrow operations
law vault_keeps_value:
  for +st: M.EscrowState
  for +step: M.EscrowStep
  for +desc_ok: Bool
  for steps: List<&2, M.EscrowStep>
  {Nat.add(M.total_locked_entries(M.vm_state(M.vm_exec_with_desc(st, step, desc_ok))),
           Nat.add(M.vm_payout(M.vm_exec_with_desc(st, step, desc_ok)),
                   M.vm_refund(M.vm_exec_with_desc(st, step, desc_ok))))
   == Nat.add(M.total_locked_entries(st), M.step_sent_amount(step)) : Nat}
  & ({M.vaults_match_entries(st) == True{} : Bool} ->
     {M.vaults_match_entries(M.vm_state(M.vm_exec_with_desc(st, step, desc_ok))) == True{} : Bool})
  & {Nat.add(M.total_locked_entries(M.vmb_state(M.vm_exec_steps(steps, st))),
             Nat.add(M.vmb_paid(M.vm_exec_steps(steps, st)),
                     M.vmb_refunded(M.vm_exec_steps(steps, st))))
     == Nat.add(M.total_locked_entries(st), M.vmb_in(M.vm_exec_steps(steps, st))) : Nat}
  & ({M.vaults_match_entries(st) == True{} : Bool} ->
     {M.vaults_match_entries(M.vmb_state(M.vm_exec_steps(steps, st))) == True{} : Bool})

# Law 2: Strict non-overlapping & exhaustive unlock vs reclaim/cancel windows AND out-of-window operation refusals across all 4 escrow contracts
law windows_do_not_overlap:
  for +now: Nat
  for +expiry: Nat
  {Bool.and(M.htlc_unlock_window(now, expiry), M.htlc_reclaim_window(now, expiry)) == False{} : Bool}
  & {Bool.or(M.htlc_unlock_window(now, expiry), M.htlc_reclaim_window(now, expiry)) == True{} : Bool}
  & {Bool.and(M.ptlc_unlock_window(now, expiry), M.ptlc_reclaim_window(now, expiry)) == False{} : Bool}
  & {Bool.or(M.ptlc_unlock_window(now, expiry), M.ptlc_reclaim_window(now, expiry)) == True{} : Bool}
  & {Bool.and(Nat.is_lt(now, expiry), M.stake_cancel_due(now, expiry)) == False{} : Bool}
  & {Bool.and(Nat.is_lt(now, expiry), M.plasma_cancel_due(now, expiry)) == False{} : Bool}
  & (@+st: M.EscrowState -> @+dp: Bool -> @+sender: Nat -> @+id: Nat -> @+maker: Nat -> @+taker: Nat ->
     @+amt: Nat -> @+ht: Nat -> @+kms: Nat -> @+hl: Nat -> @+plen: Nat -> @+ph: Nat ->
     {M.htlc_post_dp_len_ok(dp, plen) == True{} : Bool} ->
     {M.htlcs_find(M.st_htlcs(st), id) == Some{M.HtlcRec{id, maker, taker, amt, expiry, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>} ->
     {Bool.or(M.proxies_allowed(M.st_proxies(st), taker), Nat.is_eq(sender, taker)) == True{} : Bool} ->
     {Nat.is_le(expiry, now) == True{} : Bool} ->
     {M.htlc_unlock(st, dp, sender, id, now, plen, ph) == M.EscErr{M.EErrExpired{}, st} : M.EscrowRes})
  & (@+st: M.EscrowState -> @+id: Nat -> @+maker: Nat -> @+taker: Nat -> @+amt: Nat -> @+ht: Nat -> @+kms: Nat -> @+hl: Nat ->
     {M.htlcs_find(M.st_htlcs(st), id) == Some{M.HtlcRec{id, maker, taker, amt, expiry, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>} ->
     {Nat.is_lt(now, expiry) == True{} : Bool} ->
     {M.htlc_reclaim(st, maker, id, now) == M.EscErr{M.EErrReclaimNotDue{}, st} : M.EscrowRes})
  & (@+st: M.EscrowState -> @+is_proxy: Bool -> @+sender: Nat -> @+dest: Nat -> @+is_user: Bool ->
     @+id: Nat -> @+maker: Nat -> @+amt: Nat -> @+pt: Nat -> @+pl: Nat -> @+ed: Nat -> @+hrl: Bool -> @+rpt: Nat -> @+rpl: Nat ->
     @+sl: Nat -> @+wok: Bool ->
     {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{id, maker, amt, expiry, pt, pl, ed, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>} ->
     {Bool.or(Nat.is_eq(sl, 32n), Nat.is_eq(sl, 64n)) == True{} : Bool} ->
     {M.is_payable_dest(is_user, M.ptlc_effective_dest(is_proxy, sender, dest)) == True{} : Bool} ->
     {Bool.or(Nat.is_eq(ed, 0n), Nat.is_eq(M.ptlc_effective_dest(is_proxy, sender, dest), ed)) == True{} : Bool} ->
     {Nat.is_le(expiry, now) == True{} : Bool} ->
     {M.ptlc_unlock(st, is_proxy, sender, id, dest, is_user, now, sl, wok) == M.EscErr{M.EErrExpired{}, st} : M.EscrowRes})
  & (@+st: M.EscrowState -> @+with_sig: Bool -> @+id: Nat -> @+maker: Nat -> @+amt: Nat ->
     @+pt: Nat -> @+pl: Nat -> @+ed: Nat -> @+hrl: Bool -> @+rpt: Nat -> @+rpl: Nat -> @+sl: Nat -> @+wok: Bool ->
     {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{id, maker, amt, expiry, pt, pl, ed, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>} ->
     {with_sig == hrl : Bool} ->
     {Nat.is_lt(now, expiry) == True{} : Bool} ->
     {M.ptlc_reclaim(st, with_sig, maker, id, now, sl, wok) == M.EscErr{M.EErrReclaimNotDue{}, st} : M.EscrowRes})
  & (@+st: M.EscrowState -> @+dp: Bool -> @+owner: Nat -> @+id: Nat -> @+amt: Nat -> @+wa: Nat -> @+stt: Nat ->
     {M.stakes_find(M.st_stakes(st), owner, id) == Some{M.StkRec{id, owner, amt, wa, stt, 0n, expiry}} : Maybe<&2, M.StakeEntry>} ->
     {Nat.is_lt(now, expiry) == True{} : Bool} ->
     {M.stake_cancel(st, dp, owner, id, now) == M.EscErr{M.EErrRevokeNotDue{}, st} : M.EscrowRes})
  & (@+st: M.EscrowState -> @+owner: Nat -> @+id: Nat -> @+amt: Nat -> @+ben: Nat ->
     {M.fusions_find(M.st_fusions(st), owner, id) == Some{M.FusRec{id, owner, amt, expiry, ben}} : Maybe<&2, M.FusionEntry>} ->
     {Nat.is_lt(now, expiry) == True{} : Bool} ->
     {M.plasma_cancel_fuse(st, owner, id, now) == M.EscErr{M.EErrRevokeNotDue{}, st} : M.EscrowRes})

# Law 3: Any failed contract call OR descendant applySend failure rolls back all state writes, pays 0, and refunds sent_amount (spec/05 §4 Step 5)
law failed_call_or_descendant_rolls_back_all:
  for +st: M.EscrowState
  for +step: M.EscrowStep
  (@+err: M.EscrowErr -> @+st_err: M.EscrowState ->
   {M.eval_escrow_step(st, step) == M.EscErr{err, st_err} : M.EscrowRes} ->
   {M.vm_ok(M.vm_exec_escrow(st, step)) == False{} : Bool}
   & {M.vm_err(M.vm_exec_escrow(st, step)) == err : M.EscrowErr}
   & {M.vm_state(M.vm_exec_escrow(st, step)) == st : M.EscrowState}
   & {M.vm_payout(M.vm_exec_escrow(st, step)) == 0n : Nat}
   & {M.vm_refund(M.vm_exec_escrow(st, step)) == M.step_sent_amount(step) : Nat})
  & ({M.vm_ok(M.vm_exec_with_desc(st, step, False{})) == False{} : Bool}
     & {M.vm_state(M.vm_exec_with_desc(st, step, False{})) == st : M.EscrowState}
     & {M.vm_payout(M.vm_exec_with_desc(st, step, False{})) == 0n : Nat}
     & {M.vm_refund(M.vm_exec_with_desc(st, step, False{})) == M.step_sent_amount(step) : Nat})
  & (@+rcp: Nat -> @+pay: Nat -> @+st_ok: M.EscrowState ->
     {M.eval_escrow_step(st, step) == M.EscOk{rcp, pay, st_ok} : M.EscrowRes} ->
     {M.vm_err(M.vm_exec_with_desc(st, step, False{})) == M.EErrDescendantFailed{} : M.EscrowErr})

# Law 4: Abstract post-ReceiveBlock bounded descendant-count gate & rollback
#        (internal/vm/supervisor/vm.go:741-760, MaxDescendantDepth):
#        Evaluates the receive step first. A failing receive preserves its
#        original error and rollback/refund regardless of desc_depth. Only after
#        a succeeding receive is the abstract emitted descendant count desc_depth
#        checked against max_depth: desc_depth <= max_depth preserves the result
#        unchanged, while desc_depth > max_depth rolls back state to st, pays 0,
#        refunds sent_amount, and returns EErrMaxDescendantDepth.
law descendant_depth_bounded_rollback:
  for +st: M.EscrowState
  for +step: M.EscrowStep
  for +desc_depth: Nat
  for +max_depth: Nat
  (@+err: M.EscrowErr -> @+st_err: M.EscrowState ->
   {M.eval_escrow_step(st, step) == M.EscErr{err, st_err} : M.EscrowRes} ->
   {M.vm_exec_bounded_desc(st, step, desc_depth, max_depth) == M.vm_exec_escrow(st, step) : M.VmExecRes}
   & {M.vm_ok(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == False{} : Bool}
   & {M.vm_err(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == err : M.EscrowErr}
   & {M.vm_state(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == st : M.EscrowState}
   & {M.vm_payout(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == 0n : Nat}
   & {M.vm_refund(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == M.step_sent_amount(step) : Nat})
  & (@+rcp: Nat -> @+pay: Nat -> @+st_ok: M.EscrowState ->
     {M.eval_escrow_step(st, step) == M.EscOk{rcp, pay, st_ok} : M.EscrowRes} ->
     {Nat.is_lt(max_depth, desc_depth) == True{} : Bool} ->
     {M.vm_ok(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == False{} : Bool}
     & {M.vm_err(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == M.EErrMaxDescendantDepth{} : M.EscrowErr}
     & {M.vm_state(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == st : M.EscrowState}
     & {M.vm_payout(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == 0n : Nat}
     & {M.vm_refund(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == M.step_sent_amount(step) : Nat})
  & ({Nat.is_le(desc_depth, max_depth) == True{} : Bool} ->
     {M.vm_exec_bounded_desc(st, step, desc_depth, max_depth) == M.vm_exec_escrow(st, step) : M.VmExecRes})
  & {Nat.add(M.total_locked_entries(M.vm_state(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth))),
             Nat.add(M.vm_payout(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)),
                     M.vm_refund(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth))))
     == Nat.add(M.total_locked_entries(st), M.step_sent_amount(step)) : Nat}
  & ({M.vaults_match_entries(st) == True{} : Bool} ->
     {M.vaults_match_entries(M.vm_state(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth))) == True{} : Bool})

# Law 5: Only the maker/owner can reclaim or cancel across HTLC, PTLC, Stake, and Plasma
law only_the_maker_reclaims:
  for +st: M.EscrowState
  for +id: Nat
  for +maker: Nat
  for +sender: Nat
  for +now: Nat
  for +with_sig: Bool
  for +sig_len: Nat
  for +sig_ok: Bool
  for +dp: Bool
  for hne: {Nat.is_eq(sender, maker) == False{} : Bool}
  (@+tk: Nat -> @+amt: Nat -> @+exp: Nat -> @+ht: Nat -> @+kms: Nat -> @+hl: Nat ->
   {M.htlcs_find(M.st_htlcs(st), id) == Some{M.HtlcRec{id, maker, tk, amt, exp, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>} ->
   {M.htlc_reclaim(st, sender, id, now) == M.EscErr{M.EErrPermissionDenied{}, st} : M.EscrowRes})
  & (@+amt: Nat -> @+exp: Nat -> @+pt: Nat -> @+pl: Nat -> @+dst: Nat -> @+hrl: Bool -> @+rpt: Nat -> @+rpl: Nat ->
     {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{id, maker, amt, exp, pt, pl, dst, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>} ->
     {M.ptlc_reclaim(st, with_sig, sender, id, now, sig_len, sig_ok) == M.EscErr{M.EErrPermissionDenied{}, st} : M.EscrowRes})
  & (@+amt: Nat -> @+wa: Nat -> @+stt: Nat -> @+rvt: Nat -> @+exp: Nat ->
     {M.stakes_no_dup(M.st_stakes(st)) == True{} : Bool} ->
     {M.stakes_find_by_id(M.st_stakes(st), id) == Some{M.StkRec{id, maker, amt, wa, stt, rvt, exp}} : Maybe<&2, M.StakeEntry>} ->
     {M.stake_cancel(st, dp, sender, id, now) == M.EscErr{M.EErrDataNonExistent{}, st} : M.EscrowRes})
  & (@+amt: Nat -> @+eh: Nat -> @+ben: Nat ->
     {M.fusions_no_dup(M.st_fusions(st)) == True{} : Bool} ->
     {M.fusions_find_by_id(M.st_fusions(st), id) == Some{M.FusRec{id, maker, amt, eh, ben}} : Maybe<&2, M.FusionEntry>} ->
     {M.plasma_cancel_fuse(st, sender, id, now) == M.EscErr{M.EErrDataNonExistent{}, st} : M.EscrowRes})

# Law 6: Unified pay-once across all 4 escrow contracts (HTLC unlock/reclaim, PTLC unlock/reclaim, Stake cancel, Plasma cancel)
law escrow_entry_consumed_at_most_once:
  for +st: M.EscrowState
  for +id: Nat
  for +s1: Nat
  for +s2: Nat
  for +now1: Nat
  for +now2: Nat
  (@+dp1: Bool -> @+dp2: Bool -> @+plen1: Nat -> @+plen2: Nat -> @+ph1: Nat -> @+ph2: Nat ->
   @+rcp: Nat -> @+pay: Nat -> @+st1: M.EscrowState ->
   {M.htlcs_no_dup(M.st_htlcs(st)) == True{} : Bool} ->
   {M.htlc_unlock(st, dp1, s1, id, now1, plen1, ph1) == M.EscOk{rcp, pay, st1} : M.EscrowRes} ->
   ({M.htlc_post_dp_len_ok(dp2, plen2) == True{} : Bool} ->
    {M.htlc_unlock(st1, dp2, s2, id, now2, plen2, ph2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes})
   & {M.htlc_reclaim(st1, s2, id, now2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}
   & {M.esc_payout(M.htlc_unlock(st1, dp2, s2, id, now2, plen2, ph2)) == 0n : Nat}
   & {M.esc_payout(M.htlc_reclaim(st1, s2, id, now2)) == 0n : Nat})
  & (@+dp2: Bool -> @+plen2: Nat -> @+ph2: Nat ->
     @+rcp: Nat -> @+pay: Nat -> @+st1: M.EscrowState ->
     {M.htlcs_no_dup(M.st_htlcs(st)) == True{} : Bool} ->
     {M.htlc_reclaim(st, s1, id, now1) == M.EscOk{rcp, pay, st1} : M.EscrowRes} ->
     {M.htlc_reclaim(st1, s2, id, now2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}
     & ({M.htlc_post_dp_len_ok(dp2, plen2) == True{} : Bool} ->
        {M.htlc_unlock(st1, dp2, s2, id, now2, plen2, ph2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes})
     & {M.esc_payout(M.htlc_reclaim(st1, s2, id, now2)) == 0n : Nat}
     & {M.esc_payout(M.htlc_unlock(st1, dp2, s2, id, now2, plen2, ph2)) == 0n : Nat})
  & (@+ip1: Bool -> @+ip2: Bool -> @+d1: Nat -> @+d2: Nat -> @+u1: Bool -> @+u2: Bool ->
     @+sl1: Nat -> @+sl2: Nat -> @+w1: Bool -> @+w2: Bool -> @+ws: Bool ->
     @+rcp: Nat -> @+pay: Nat -> @+st1: M.EscrowState ->
     {M.ptlcs_no_dup(M.st_ptlcs(st)) == True{} : Bool} ->
     {M.ptlc_unlock(st, ip1, s1, id, d1, u1, now1, sl1, w1) == M.EscOk{rcp, pay, st1} : M.EscrowRes} ->
     ({Bool.or(Nat.is_eq(sl2, 32n), Nat.is_eq(sl2, 64n)) == True{} : Bool} ->
      {M.is_payable_dest(u2, M.ptlc_effective_dest(ip2, s2, d2)) == True{} : Bool} ->
      {M.ptlc_unlock(st1, ip2, s2, id, d2, u2, now2, sl2, w2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes})
     & {M.ptlc_reclaim(st1, ws, s2, id, now2, sl2, w2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}
     & {M.esc_payout(M.ptlc_unlock(st1, ip2, s2, id, d2, u2, now2, sl2, w2)) == 0n : Nat}
     & {M.esc_payout(M.ptlc_reclaim(st1, ws, s2, id, now2, sl2, w2)) == 0n : Nat})
  & (@+ws1: Bool -> @+ws2: Bool -> @+ip2: Bool -> @+d2: Nat -> @+u2: Bool ->
     @+sl1: Nat -> @+sl2: Nat -> @+ok1: Bool -> @+ok2: Bool ->
     @+rcp: Nat -> @+pay: Nat -> @+st1: M.EscrowState ->
     {M.ptlcs_no_dup(M.st_ptlcs(st)) == True{} : Bool} ->
     {M.ptlc_reclaim(st, ws1, s1, id, now1, sl1, ok1) == M.EscOk{rcp, pay, st1} : M.EscrowRes} ->
     {M.ptlc_reclaim(st1, ws2, s2, id, now2, sl2, ok2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}
     & ({Bool.or(Nat.is_eq(sl2, 32n), Nat.is_eq(sl2, 64n)) == True{} : Bool} ->
        {M.is_payable_dest(u2, M.ptlc_effective_dest(ip2, s2, d2)) == True{} : Bool} ->
        {M.ptlc_unlock(st1, ip2, s2, id, d2, u2, now2, sl2, ok2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes})
     & {M.esc_payout(M.ptlc_reclaim(st1, ws2, s2, id, now2, sl2, ok2)) == 0n : Nat}
     & {M.esc_payout(M.ptlc_unlock(st1, ip2, s2, id, d2, u2, now2, sl2, ok2)) == 0n : Nat})
  & (@+dp1: Bool -> @+dp2: Bool -> @+amt: Nat -> @+wa: Nat -> @+stt: Nat -> @+exp: Nat ->
     {M.stakes_find(M.st_stakes(st), s1, id) == Some{M.StkRec{id, s1, amt, wa, stt, 0n, exp}} : Maybe<&2, M.StakeEntry>} ->
     {Nat.is_le(exp, now1) == True{} : Bool} ->
     {M.esc_is_ok(M.stake_cancel(st, dp1, s1, id, now1)) == True{} : Bool}
     & {M.esc_payout(M.stake_cancel(st, dp1, s1, id, now1)) == amt : Nat}
     & {M.esc_payout(M.stake_cancel(M.esc_state(M.stake_cancel(st, dp1, s1, id, now1)), dp2, s1, id, now2)) == 0n : Nat})
  & (@+rcp: Nat -> @+pay: Nat -> @+st1: M.EscrowState ->
     {M.fusions_no_dup(M.st_fusions(st)) == True{} : Bool} ->
     {M.plasma_cancel_fuse(st, s1, id, now1) == M.EscOk{rcp, pay, st1} : M.EscrowRes} ->
     {M.plasma_cancel_fuse(st1, s1, id, now2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}
     & {M.esc_payout(M.plasma_cancel_fuse(st1, s1, id, now2)) == 0n : Nat})

# =============================================================================
# Group 2: HTLC Soundness & Spork-Gated Rules (7-10)
# =============================================================================

# Law 7: HTLC Create validates hash type {0,1}, 32B digest, positive amount, and future expiry
law htlc_create_validates_params_and_expiry:
  for +st: M.EscrowState
  for +id: Nat
  for +maker: Nat
  for +taker: Nat
  for +amt_p: Nat
  for +now: Nat
  for +expiry: Nat
  for +ht: Nat
  for +lock_len: Nat
  for +kms: Nat
  for +hl: Nat
  ({Nat.is_le(2n, ht) == True{} : Bool} ->
   {M.htlc_create(st, id, maker, taker, 1n+amt_p, now, expiry, ht, lock_len, kms, hl) == M.EscErr{M.EErrInvalidHashType{}, st} : M.EscrowRes})
  & ({M.htlc_hash_type_ok(ht) == True{} : Bool} ->
     {Nat.is_eq(lock_len, 32n) == False{} : Bool} ->
     {M.htlc_create(st, id, maker, taker, 1n+amt_p, now, expiry, ht, lock_len, kms, hl) == M.EscErr{M.EErrInvalidHashDigest{}, st} : M.EscrowRes})
  & ({M.htlc_hash_type_ok(ht) == True{} : Bool} ->
     {M.htlc_create(st, id, maker, taker, 0n, now, expiry, ht, 32n, kms, hl) == M.EscErr{M.EErrInvalidTokenOrAmount{}, st} : M.EscrowRes})
  & ({M.htlc_hash_type_ok(ht) == True{} : Bool} ->
     {Nat.is_le(expiry, now) == True{} : Bool} ->
     {M.htlc_create(st, id, maker, taker, 1n+amt_p, now, expiry, ht, 32n, kms, hl) == M.EscErr{M.EErrInvalidExpirationTime{}, st} : M.EscrowRes})
  & ({M.htlc_hash_type_ok(ht) == True{} : Bool} ->
     {Nat.is_lt(now, expiry) == True{} : Bool} ->
     {M.htlcs_has(M.st_htlcs(st), id) == False{} : Bool} ->
     {M.esc_is_ok(M.htlc_create(st, id, maker, taker, 1n+amt_p, now, expiry, ht, 32n, kms, hl)) == True{} : Bool}
     & {M.htlcs_find(M.st_htlcs(M.esc_state(M.htlc_create(st, id, maker, taker, 1n+amt_p, now, expiry, ht, 32n, kms, hl))), id)
        == Some{M.HtlcRec{id, maker, taker, 1n+amt_p, expiry, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>}
     & ({M.htlcs_no_dup(M.st_htlcs(st)) == True{} : Bool} ->
        {M.htlcs_no_dup(M.st_htlcs(M.esc_state(M.htlc_create(st, id, maker, taker, 1n+amt_p, now, expiry, ht, 32n, kms, hl)))) == True{} : Bool}))

# Law 8: HTLC Unlock enforces preimage size <= KeyMaxSize, exact hash lock match, and pays HashLocked (taker)
law htlc_unlock_requires_valid_preimage_size_and_hash:
  for +st: M.EscrowState
  for +dp: Bool
  for +sender: Nat
  for +id: Nat
  for +maker: Nat
  for +taker: Nat
  for +amt: Nat
  for +now: Nat
  for +expiry: Nat
  for +ht: Nat
  for +kms: Nat
  for +hl: Nat
  for +plen: Nat
  for +ph: Nat
  for hsend: {M.htlc_post_dp_len_ok(dp, plen) == True{} : Bool}
  for hfind: {M.htlcs_find(M.st_htlcs(st), id) == Some{M.HtlcRec{id, maker, taker, amt, expiry, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>}
  for hpxy: {Bool.or(M.proxies_allowed(M.st_proxies(st), taker), Nat.is_eq(sender, taker)) == True{} : Bool}
  for hwin: {Nat.is_lt(now, expiry) == True{} : Bool}
  ({Nat.is_lt(kms, plen) == True{} : Bool} ->
   {M.htlc_unlock(st, dp, sender, id, now, plen, ph) == M.EscErr{M.EErrInvalidPreimage{}, st} : M.EscrowRes})
  & ({Nat.is_le(plen, kms) == True{} : Bool} ->
     {Nat.is_eq(ph, hl) == False{} : Bool} ->
     {M.htlc_unlock(st, dp, sender, id, now, plen, ph) == M.EscErr{M.EErrInvalidPreimage{}, st} : M.EscrowRes})
  & ({Nat.is_le(plen, kms) == True{} : Bool} ->
     {M.esc_is_ok(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == True{} : Bool}
     & {M.esc_recipient(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == taker : Nat}
     & {M.esc_payout(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == amt : Nat})

# Law 9: HTLC Unlock post-DP <= 255B preimage send gate (enforced post-DP, inactive pre-DP)
law htlc_unlock_post_dp_255_byte_send_gate:
  for +st: M.EscrowState
  for +sender: Nat
  for +id: Nat
  for +now: Nat
  for +plen: Nat
  for +ph: Nat
  ({Nat.is_lt(255n, plen) == True{} : Bool} ->
   {M.htlc_unlock_send_ok(True{}, 0n, plen) == False{} : Bool}
   & {M.htlc_unlock(st, True{}, sender, id, now, plen, ph) == M.EscErr{M.EErrInvalidPreimage{}, st} : M.EscrowRes})
  & ({Nat.is_le(plen, 255n) == True{} : Bool} ->
     {M.htlc_unlock_send_ok(True{}, 0n, plen) == True{} : Bool})
  & {M.htlc_unlock_send_ok(False{}, 0n, plen) == True{} : Bool}

# Law 10: HTLC 3-state proxy unlock semantics (absent -> allowed, Deny blocks non-taker only, Allow re-enables)
law htlc_proxy_unlock_three_state_semantics:
  for +st: M.EscrowState
  for +id: Nat
  for +maker: Nat
  for +taker: Nat
  for +proxy: Nat
  for +amt: Nat
  for +now: Nat
  for +expiry: Nat
  for +ht: Nat
  for +kms: Nat
  for +hl: Nat
  for +plen: Nat
  for hne: {Nat.is_eq(proxy, taker) == False{} : Bool}
  for hfind: {M.htlcs_find(M.st_htlcs(st), id) == Some{M.HtlcRec{id, maker, taker, amt, expiry, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>}
  for hwin: {Nat.is_lt(now, expiry) == True{} : Bool}
  for hlen: {Nat.is_le(plen, kms) == True{} : Bool}
  {M.proxies_allowed(Nil{}, taker) == True{} : Bool}
  & {M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st, taker, False{})), False{}, proxy, id, now, plen, hl)
     == M.EscErr{M.EErrPermissionDenied{}, M.esc_state(M.htlc_set_proxy(st, taker, False{}))} : M.EscrowRes}
  & {M.esc_is_ok(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st, taker, False{})), False{}, taker, id, now, plen, hl)) == True{} : Bool}
  & {M.esc_is_ok(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(M.esc_state(M.htlc_set_proxy(st, taker, False{})), taker, True{})), False{}, proxy, id, now, plen, hl)) == True{} : Bool}
  & {M.esc_recipient(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st, taker, True{})), False{}, proxy, id, now, plen, hl)) == taker : Nat}

# =============================================================================
# Group 3: PTLC Soundness Rules (11-16)
# =============================================================================

# Law 11: PTLC Secp256k1 (type 2) forbidden as reclaim lock AND requires non-zero payable destination on Create
law ptlc_secp256k1_forbidden_as_reclaim_lock_and_requires_destination:
  for +st: M.EscrowState
  for +id: Nat
  for +maker: Nat
  for +amt_p: Nat
  for +now: Nat
  for +expiry: Nat
  for +pl: Nat
  for +dst_p: Nat
  for +rlen: Nat
  for +rpl: Nat
  for +bad_pt: Nat
  {M.ptlc_reclaim_point_type_ok(0n) == True{} : Bool}
  & {M.ptlc_reclaim_point_type_ok(1n) == True{} : Bool}
  & {M.ptlc_reclaim_point_type_ok(2n) == False{} : Bool}
  & ({Nat.is_le(2n, bad_pt) == True{} : Bool} ->
     {M.ptlc_create(st, id, maker, 1n+amt_p, now, expiry, 0n, 32n, pl, 1n+dst_p, True{}, True{}, bad_pt, rlen, rpl)
      == M.EscErr{M.EErrInvalidPointType{}, st} : M.EscrowRes})
  & {M.ptlc_create(st, id, maker, 1n+amt_p, now, expiry, 2n, 33n, pl, 0n, True{}, False{}, 0n, 0n, 0n)
     == M.EscErr{M.EErrInvalidDestination{}, st} : M.EscrowRes}

# Law 12: PTLC payable destination & bound-destination enforcement on Unlock / ProxyUnlock
law ptlc_payable_destination_enforced:
  for +st: M.EscrowState
  for +is_proxy: Bool
  for +sender: Nat
  for +id: Nat
  for +dest: Nat
  for +is_user: Bool
  for +now: Nat
  for +sig_len: Nat
  for +wok: Bool
  for hlen: {Bool.or(Nat.is_eq(sig_len, 32n), Nat.is_eq(sig_len, 64n)) == True{} : Bool}
  {M.is_payable_dest(False{}, dest) == False{} : Bool}
  & {M.is_payable_dest(is_user, 0n) == False{} : Bool}
  & {M.ptlc_unlock(st, is_proxy, sender, id, dest, False{}, now, sig_len, wok) == M.EscErr{M.EErrInvalidDestination{}, st} : M.EscrowRes}
  & {M.ptlc_unlock(st, True{}, sender, id, 0n, is_user, now, sig_len, wok) == M.EscErr{M.EErrInvalidDestination{}, st} : M.EscrowRes}
  & (@+mk: Nat -> @+amt: Nat -> @+exp: Nat -> @+pt: Nat -> @+pl: Nat -> @+ed_p: Nat -> @+hrl: Bool -> @+rpt: Nat -> @+rpl: Nat ->
     {M.is_payable_dest(is_user, M.ptlc_effective_dest(is_proxy, sender, dest)) == True{} : Bool} ->
     {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{id, mk, amt, exp, pt, pl, 1n+ed_p, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>} ->
     {Nat.is_eq(M.ptlc_effective_dest(is_proxy, sender, dest), 1n+ed_p) == False{} : Bool} ->
     {M.ptlc_unlock(st, is_proxy, sender, id, dest, is_user, now, sig_len, wok) == M.EscErr{M.EErrPermissionDenied{}, st} : M.EscrowRes})

# Law 13: PTLC witness length & error-code rules (Secp256k1 -> ErrInvalidPointScalar; ED25519/BIP340 -> ErrInvalidPointSignature)
law ptlc_unlock_witness_rules_and_error_codes:
  for +st: M.EscrowState
  for +is_proxy: Bool
  for +sender: Nat
  for +id: Nat
  for +dest: Nat
  for +is_user: Bool
  for +now: Nat
  for +sig_len: Nat
  for +wok: Bool
  ({Nat.is_eq(sig_len, 32n) == False{} : Bool} ->
   {Nat.is_eq(sig_len, 64n) == False{} : Bool} ->
   {M.ptlc_unlock(st, is_proxy, sender, id, dest, is_user, now, sig_len, wok) == M.EscErr{M.EErrInvalidPointSignature{}, st} : M.EscrowRes})
  & (@+mk: Nat -> @+amt: Nat -> @+exp: Nat -> @+pl: Nat -> @+ed: Nat -> @+hrl: Bool -> @+rpt: Nat -> @+rpl: Nat ->
     {M.is_payable_dest(is_user, M.ptlc_effective_dest(is_proxy, sender, dest)) == True{} : Bool} ->
     {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{id, mk, amt, exp, 2n, pl, ed, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>} ->
     {Bool.or(Nat.is_eq(ed, 0n), Nat.is_eq(M.ptlc_effective_dest(is_proxy, sender, dest), ed)) == True{} : Bool} ->
     {Nat.is_lt(now, exp) == True{} : Bool} ->
     {M.ptlc_unlock(st, is_proxy, sender, id, dest, is_user, now, 64n, True{}) == M.EscErr{M.EErrInvalidPointScalar{}, st} : M.EscrowRes}
     & {M.ptlc_unlock(st, is_proxy, sender, id, dest, is_user, now, 32n, False{}) == M.EscErr{M.EErrInvalidPointScalar{}, st} : M.EscrowRes})
  & (@+mk: Nat -> @+amt: Nat -> @+exp: Nat -> @+pl: Nat -> @+ed: Nat -> @+hrl: Bool -> @+rpt: Nat -> @+rpl: Nat ->
     {M.is_payable_dest(is_user, M.ptlc_effective_dest(is_proxy, sender, dest)) == True{} : Bool} ->
     {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{id, mk, amt, exp, 0n, pl, ed, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>} ->
     {Bool.or(Nat.is_eq(ed, 0n), Nat.is_eq(M.ptlc_effective_dest(is_proxy, sender, dest), ed)) == True{} : Bool} ->
     {Nat.is_lt(now, exp) == True{} : Bool} ->
     {M.ptlc_unlock(st, is_proxy, sender, id, dest, is_user, now, 32n, True{}) == M.EscErr{M.EErrInvalidPointSignature{}, st} : M.EscrowRes}
     & {M.ptlc_unlock(st, is_proxy, sender, id, dest, is_user, now, 64n, False{}) == M.EscErr{M.EErrInvalidPointSignature{}, st} : M.EscrowRes})

# Law 14: PTLC ProxyUnlock pays explicit destination (not sender), while direct Unlock pays sender
law ptlc_proxy_unlock_pays_explicit_destination:
  for +st: M.EscrowState
  for +sender_p: Nat
  for +dest_p: Nat
  for +id: Nat
  for +mk: Nat
  for +amt: Nat
  for +now: Nat
  for +exp: Nat
  for +pl: Nat
  for +hrl: Bool
  for +rpt: Nat
  for +rpl: Nat
  for hfind: {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{id, mk, amt, exp, 0n, pl, 0n, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>}
  for hwin: {Nat.is_lt(now, exp) == True{} : Bool}
  {M.esc_is_ok(M.ptlc_unlock(st, True{}, 1n+sender_p, id, 1n+dest_p, True{}, now, 64n, True{})) == True{} : Bool}
  & {M.esc_recipient(M.ptlc_unlock(st, True{}, 1n+sender_p, id, 1n+dest_p, True{}, now, 64n, True{})) == 1n+dest_p : Nat}
  & {M.esc_payout(M.ptlc_unlock(st, True{}, 1n+sender_p, id, 1n+dest_p, True{}, now, 64n, True{})) == amt : Nat}
  & {M.esc_is_ok(M.ptlc_unlock(st, False{}, 1n+sender_p, id, 1n+dest_p, True{}, now, 64n, True{})) == True{} : Bool}
  & {M.esc_recipient(M.ptlc_unlock(st, False{}, 1n+sender_p, id, 1n+dest_p, True{}, now, 64n, True{})) == 1n+sender_p : Nat}

# Law 15: PTLC Reclaim without signature is rejected when a reclaim lock ([0x02]) exists
law ptlc_reclaim_without_signature_rejected_when_reclaim_lock_present:
  for +st: M.EscrowState
  for +id: Nat
  for +maker: Nat
  for +amt: Nat
  for +now: Nat
  for +exp: Nat
  for +pt: Nat
  for +pl: Nat
  for +ed: Nat
  for +rpt: Nat
  for +rpl: Nat
  for +sl: Nat
  for +sok: Bool
  for hfind: {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{id, maker, amt, exp, pt, pl, ed, True{}, rpt, rpl}} : Maybe<&2, M.PtlcEntry>}
  for hdue: {Nat.is_le(exp, now) == True{} : Bool}
  {M.ptlc_reclaim(st, False{}, maker, id, now, sl, sok) == M.EscErr{M.EErrReclaimSignatureRequired{}, st} : M.EscrowRes}

# Law 16: PTLC ReclaimWithSignature rejects absent lock (ErrNoReclaimLock), requires 64B valid sig, and succeeds when valid
law ptlc_reclaim_with_signature_requires_reclaim_lock_and_valid_64b_sig:
  for +st: M.EscrowState
  for +id: Nat
  for +maker: Nat
  for +amt: Nat
  for +now: Nat
  for +exp: Nat
  for +pt: Nat
  for +pl: Nat
  for +ed: Nat
  for +rpt: Nat
  for +rpl: Nat
  for +sl: Nat
  for +sok: Bool
  for hdue: {Nat.is_le(exp, now) == True{} : Bool}
  ({M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{id, maker, amt, exp, pt, pl, ed, False{}, rpt, rpl}} : Maybe<&2, M.PtlcEntry>} ->
   {M.ptlc_reclaim(st, True{}, maker, id, now, sl, sok) == M.EscErr{M.EErrNoReclaimLock{}, st} : M.EscrowRes})
  & ({M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{id, maker, amt, exp, pt, pl, ed, True{}, rpt, rpl}} : Maybe<&2, M.PtlcEntry>} ->
     ({Nat.is_eq(sl, 64n) == False{} : Bool} ->
      {M.ptlc_reclaim(st, True{}, maker, id, now, sl, sok) == M.EscErr{M.EErrInvalidPointSignature{}, st} : M.EscrowRes})
     & {M.ptlc_reclaim(st, True{}, maker, id, now, 64n, False{}) == M.EscErr{M.EErrInvalidPointSignature{}, st} : M.EscrowRes}
     & {M.esc_is_ok(M.ptlc_reclaim(st, True{}, maker, id, now, 64n, True{})) == True{} : Bool}
     & {M.esc_recipient(M.ptlc_reclaim(st, True{}, maker, id, now, 64n, True{})) == maker : Nat}
     & {M.esc_payout(M.ptlc_reclaim(st, True{}, maker, id, now, 64n, True{})) == amt : Nat})

# =============================================================================
# Group 4: Stake Soundness & Spork-Gated Rules (17-18)
# =============================================================================

# Law 17: Stake Create validates amount >= min_stake > 0, months in 1..12, and computes weighted_amount
law stake_create_period_bounds_and_weighted_amount:
  for +st: M.EscrowState
  for +id: Nat
  for +owner: Nat
  for +amt_p: Nat
  for +min_s: Nat
  for +months: Nat
  for +unit_s: Nat
  for +now: Nat
  {M.stake_create(st, id, owner, 0n, min_s, months, unit_s, now) == M.EscErr{M.EErrInvalidTokenOrAmount{}, st} : M.EscrowRes}
  & ({Nat.is_le(min_s, 1n+amt_p) == True{} : Bool} ->
     {M.stake_create(st, id, owner, 1n+amt_p, min_s, 0n, unit_s, now) == M.EscErr{M.EErrInvalidStakingPeriod{}, st} : M.EscrowRes}
     & ({Nat.is_lt(12n, months) == True{} : Bool} ->
        {M.stake_create(st, id, owner, 1n+amt_p, min_s, months, unit_s, now) == M.EscErr{M.EErrInvalidStakingPeriod{}, st} : M.EscrowRes})
     & ({M.stake_period_ok(months) == True{} : Bool} ->
        {M.stakes_has_id(M.st_stakes(st), id) == False{} : Bool} ->
        {M.esc_is_ok(M.stake_create(st, id, owner, 1n+amt_p, min_s, months, unit_s, now)) == True{} : Bool}
        & {M.stakes_find(M.st_stakes(M.esc_state(M.stake_create(st, id, owner, 1n+amt_p, min_s, months, unit_s, now))), owner, id)
           == Some{M.StkRec{id, owner, 1n+amt_p, M.stake_weight(months, 1n+amt_p), now, 0n, Nat.add(now, Nat.mul(months, unit_s))}} : Maybe<&2, M.StakeEntry>}))

# Law 18: Pre-DP Stake Cancel overwrites revoke_time with 0 payout vs Post-DP ErrStakeAlreadyRevoked
law stake_cancel_pre_dp_zero_overwrite_vs_post_dp_already_revoked:
  for +st: M.EscrowState
  for +dp1: Bool
  for +owner: Nat
  for +id: Nat
  for +amt: Nat
  for +wa: Nat
  for +stt: Nat
  for +exp: Nat
  for +t1: Nat
  for +now2: Nat
  for hfind: {M.stakes_find(M.st_stakes(st), owner, id) == Some{M.StkRec{id, owner, amt, wa, stt, 0n, exp}} : Maybe<&2, M.StakeEntry>}
  for hdue1: {Nat.is_le(exp, 1n+t1) == True{} : Bool}
  for hdue2: {Nat.is_le(exp, now2) == True{} : Bool}
  {M.stake_cancel(M.esc_state(M.stake_cancel(st, dp1, owner, id, 1n+t1)), True{}, owner, id, now2)
   == M.EscErr{M.EErrStakeAlreadyRevoked{}, M.esc_state(M.stake_cancel(st, dp1, owner, id, 1n+t1))} : M.EscrowRes}
  & {M.esc_is_ok(M.stake_cancel(M.esc_state(M.stake_cancel(st, dp1, owner, id, 1n+t1)), False{}, owner, id, now2)) == True{} : Bool}
  & {M.esc_payout(M.stake_cancel(M.esc_state(M.stake_cancel(st, dp1, owner, id, 1n+t1)), False{}, owner, id, now2)) == 0n : Nat}
  & {M.stakes_find(M.st_stakes(M.esc_state(M.stake_cancel(M.esc_state(M.stake_cancel(st, dp1, owner, id, 1n+t1)), False{}, owner, id, now2))), owner, id)
     == Some{M.StkRec{id, owner, 0n, wa, stt, now2, exp}} : Maybe<&2, M.StakeEntry>}
