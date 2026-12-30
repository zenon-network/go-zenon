import Base
import ./model.bend as M

# Phase 5B (`bridge_swap`) universal laws — 16 open, non-vacuous theorems
# covering SwapContract, BridgeContract (including PR #359 guards), and
# LiquidityContract (spec/09 §3.6 #2, spec/07 §2, §5, §6).

# --- SwapContract (Laws 1-2) ---

# 1. Claiming a positive Swap entry zeroes it; any subsequent claim is refused.
law swap_claim_once:
  for +es: List<&2, M.SwapEntry>
  for +kid: Nat
  for +e1: Nat
  for +e2: Nat
  for hok: {M.swap_status_ok(M.sres_status(M.swap_retrieve(es, kid, e1))) == True{} : Bool}
  {M.swap_status_ok(M.sres_status(M.swap_retrieve(M.sres_entries(M.swap_retrieve(es, kid, e1)), kid, e2))) == False{} : Bool} &
  {M.sres_znn(M.swap_retrieve(M.sres_entries(M.swap_retrieve(es, kid, e1)), kid, e2)) == 0n : Nat} &
  {M.sres_qsr(M.swap_retrieve(M.sres_entries(M.swap_retrieve(es, kid, e1)), kid, e2)) == 0n : Nat}

# 2. Swap decay full specification: 100% through epoch 118, monotone non-increasing,
#    -10% every 30 epochs from epoch 90, 0% from epoch 389 onward, and universal <= 100% / <= amt bounds.
law swap_decay_spec:
  for +e_le118: Nat
  for +e1: Nat
  for +e2: Nat
  for +e_ge389: Nat
  for +amt: Nat
  for hle118: {Nat.is_le(e_le118, 118n) == True{} : Bool}
  for hle: {Nat.is_le(e1, e2) == True{} : Bool}
  for hge389: {Nat.is_le(389n, e_ge389) == True{} : Bool}
  {M.swap_decay_pct(e_le118) == 100n : Nat} &
  {Nat.is_le(M.swap_decay_pct(e2), M.swap_decay_pct(e1)) == True{} : Bool} &
  {M.swap_decay_pct(Nat.add(Nat.add(90n, e1), 30n)) == Nat.sub(M.swap_decay_pct(Nat.add(90n, e1)), 10n) : Nat} &
  {M.swap_decay_pct(e_ge389) == 0n : Nat} &
  {M.swap_apply_decay(amt, M.swap_decay_pct(e_ge389)) == 0n : Nat} &
  {Nat.is_le(M.swap_decay_pct(e1), 100n) == True{} : Bool} &
  {Nat.is_le(M.swap_apply_decay(amt, M.swap_decay_pct(e1)), amt) == True{} : Bool}

# --- BridgeContract Wrap, Unwrap, Redeem, Halt, TimeChallenge, Guardians (Laws 3-11) ---

# 3. Bridge wrap/unwrap/redeem conservation: fee <= amt and fee + net == amt,
#    owned wrap burns exact net & keeps fee without touching locked, unowned wrap
#    locks full amount & burns 0, and unowned wrap+unwrap+redeem restores locked
#    vault exactly while refusing over-vault redemptions.
law bridge_wrap_unwrap_redeem_conservation:
  for +owned: Bool
  for +amt: Nat
  for +ap: Nat
  for +fee_pct: Nat
  for +bp: Nat
  for +locked: Nat
  for +fees: Nat
  for +burned: Nat
  for +tx_h: Nat
  for +log_i: Nat
  for +reg_h: Nat
  for +delay: Nat
  for +hfee: {Nat.is_le(fee_pct, 1n+bp) == True{} : Bool}
  {Nat.is_le(M.wres_fee(M.bridge_wrap(owned, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned})), amt) == True{} : Bool} &
  {Nat.add(M.wres_fee(M.bridge_wrap(owned, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned})), M.wres_net(M.bridge_wrap(owned, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned}))) == amt : Nat} &
  {M.wvault_locked(M.wres_vault(M.bridge_wrap(True{}, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned}))) == locked : Nat} &
  {M.wvault_fees(M.wres_vault(M.bridge_wrap(True{}, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned}))) == Nat.add(fees, M.wres_fee(M.bridge_wrap(True{}, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned}))) : Nat} &
  {M.wvault_burned(M.wres_vault(M.bridge_wrap(True{}, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned}))) == Nat.add(burned, M.wres_burn_delta(M.bridge_wrap(True{}, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned}))) : Nat} &
  {Nat.add(M.wres_burn_delta(M.bridge_wrap(True{}, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned})), M.wres_fee(M.bridge_wrap(True{}, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned}))) == amt : Nat} &
  {M.wvault_locked(M.wres_vault(M.bridge_wrap(False{}, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned}))) == Nat.add(locked, amt) : Nat} &
  {M.wvault_fees(M.wres_vault(M.bridge_wrap(False{}, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned}))) == Nat.add(fees, M.wres_fee(M.bridge_wrap(False{}, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned}))) : Nat} &
  {M.wvault_burned(M.wres_vault(M.bridge_wrap(False{}, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned}))) == burned : Nat} &
  {M.wres_burn_delta(M.bridge_wrap(False{}, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned})) == 0n : Nat} &
  {M.bstate_locked(M.bres_state(M.bridge_redeem(True{}, M.bres_state(M.bridge_unwrap(True{}, M.BState{Nil{}, M.wvault_locked(M.wres_vault(M.bridge_wrap(False{}, 1n+ap, fee_pct, 1n+bp, M.WVault{locked, 0n, 0n})))}, tx_h, log_i, reg_h, 1n+ap, False{})), tx_h, log_i, Nat.add(reg_h, delay), delay))) == locked : Nat} &
  {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.bres_state(M.bridge_unwrap(True{}, M.BState{Nil{}, locked}, tx_h, log_i, reg_h, Nat.add(locked, 1n+ap), False{})), tx_h, log_i, Nat.add(reg_h, delay), delay))) == False{} : Bool}

# 4. Unwrap requests are keyed uniquely by composite (txHash, logIndex).
law unwrap_txhash_logindex_unique:
  for +bs: M.BridgeState
  for +tx_h: Nat
  for +li1: Nat
  for +li2: Nat
  for +reg_h: Nat
  for +ap: Nat
  for +owned: Bool
  for hfresh1: {M.unwrap_find(M.bstate_unwraps(bs), tx_h, li1) == None{} : Maybe<&2, M.UnwrapRec>}
  for hfresh2: {M.unwrap_find(M.bstate_unwraps(bs), tx_h, li2) == None{} : Maybe<&2, M.UnwrapRec>}
  for hneq: {Nat.is_eq(li1, li2) == False{} : Bool}
  {M.bstatus_ok(M.bres_status(M.bridge_unwrap(True{}, bs, tx_h, li1, reg_h, 1n+ap, owned))) == True{} : Bool} &
  {M.bstatus_ok(M.bres_status(M.bridge_unwrap(True{}, M.bres_state(M.bridge_unwrap(True{}, bs, tx_h, li1, reg_h, 1n+ap, owned)), tx_h, li1, reg_h, 1n+ap, owned))) == False{} : Bool} &
  {M.bstatus_ok(M.bres_status(M.bridge_unwrap(True{}, M.bres_state(M.bridge_unwrap(True{}, bs, tx_h, li1, reg_h, 1n+ap, owned)), tx_h, li2, reg_h, 1n+ap, owned))) == True{} : Bool}

# 5. Redeem refuses early requests (< reg_h + delay), refuses revoked requests,
#    and refuses any second redemption (paying 0).
law redeem_guard_and_once_only:
  for +bs_fresh: M.BridgeState
  for +bs_red: M.BridgeState
  for +tx_h: Nat
  for +log_i: Nat
  for +reg_h: Nat
  for +ap: Nat
  for +owned: Bool
  for +delay: Nat
  for +h_early: Nat
  for +h_due: Nat
  for +h1: Nat
  for +h2: Nat
  for +d1: Nat
  for +d2: Nat
  for hfresh: {M.unwrap_find(M.bstate_unwraps(bs_fresh), tx_h, log_i) == None{} : Maybe<&2, M.UnwrapRec>}
  for hearth: {Nat.is_lt(h_early, Nat.add(reg_h, delay)) == True{} : Bool}
  for hdue: {Nat.is_le(Nat.add(reg_h, delay), h_due) == True{} : Bool}
  for hok: {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, bs_red, tx_h, log_i, h1, d1))) == True{} : Bool}
  {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.bres_state(M.bridge_unwrap(True{}, bs_fresh, tx_h, log_i, reg_h, 1n+ap, owned)), tx_h, log_i, h_early, delay))) == False{} : Bool} &
  {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.bres_state(M.bridge_revoke_unwrap(M.bres_state(M.bridge_unwrap(True{}, bs_fresh, tx_h, log_i, reg_h, 1n+ap, owned)), tx_h, log_i)), tx_h, log_i, h_due, delay))) == False{} : Bool} &
  {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.bres_state(M.bridge_redeem(True{}, bs_red, tx_h, log_i, h1, d1)), tx_h, log_i, h2, d2))) == False{} : Bool} &
  {M.bres_paid(M.bridge_redeem(True{}, M.bres_state(M.bridge_redeem(True{}, bs_red, tx_h, log_i, h1, d1)), tx_h, log_i, h2, d2)) == 0n : Nat}

# 6. PR #359 guard: Bridge.Redeem enforces exact (TokenStandard, TokenAddress) pair match
#    AND pair.Redeemable == true inside the modeled redemption transition: if SetTokenPair
#    changes the address or disables redemption after unwrap registration, redemption fails
#    with paid=0 and leaves BOTH the request record and locked vault unchanged, while an
#    unchanged redeemable pair on a due, funded request succeeds and deducts the vault.
law bridge_redeem_requires_pair_match_and_redeemable:
  for +tx_h: Nat
  for +log_i: Nat
  for +reg_h: Nat
  for +ap: Nat
  for +delay: Nat
  for +locked: Nat
  for +req_zts: Nat
  for +req_addr: Nat
  for +pair_zts: Nat
  for +pair_addr: Nat
  for +redeemable: Bool
  for +other_zts: Nat
  for +other_addr: Nat
  for hz_neq: {Nat.is_eq(req_zts, other_zts) == False{} : Bool}
  for ha_neq: {Nat.is_eq(req_addr, other_addr) == False{} : Bool}
  for hvault: {Nat.is_le(1n+ap, locked) == True{} : Bool}
  {M.bridge_redeem_pair_check(req_zts, req_addr, pair_zts, pair_addr, redeemable)
   == Bool.and(Bool.and(Nat.is_eq(req_zts, pair_zts), Nat.is_eq(req_addr, pair_addr)), redeemable) : Bool} &
  {M.bstatus_ok(M.bres_status(M.bridge_redeem_with_pair(True{}, M.bres_state(M.bridge_unwrap_pair(True{}, M.BState{Nil{}, locked}, tx_h, log_i, reg_h, 1n+ap, False{}, req_zts, req_addr)), tx_h, log_i, Nat.add(reg_h, delay), delay, req_zts, req_addr, True{}))) == True{} : Bool} &
  {M.bres_paid(M.bridge_redeem_with_pair(True{}, M.bres_state(M.bridge_unwrap_pair(True{}, M.BState{Nil{}, locked}, tx_h, log_i, reg_h, 1n+ap, False{}, req_zts, req_addr)), tx_h, log_i, Nat.add(reg_h, delay), delay, req_zts, req_addr, True{})) == 1n+ap : Nat} &
  {M.bstate_locked(M.bres_state(M.bridge_redeem_with_pair(True{}, M.bres_state(M.bridge_unwrap_pair(True{}, M.BState{Nil{}, locked}, tx_h, log_i, reg_h, 1n+ap, False{}, req_zts, req_addr)), tx_h, log_i, Nat.add(reg_h, delay), delay, req_zts, req_addr, True{}))) == Nat.sub(locked, 1n+ap) : Nat} &
  {M.bstatus_ok(M.bres_status(M.bridge_redeem_with_pair(True{}, M.bres_state(M.bridge_unwrap_pair(True{}, M.BState{Nil{}, locked}, tx_h, log_i, reg_h, 1n+ap, False{}, req_zts, req_addr)), tx_h, log_i, Nat.add(reg_h, delay), delay, req_zts, other_addr, True{}))) == False{} : Bool} &
  {M.bres_paid(M.bridge_redeem_with_pair(True{}, M.bres_state(M.bridge_unwrap_pair(True{}, M.BState{Nil{}, locked}, tx_h, log_i, reg_h, 1n+ap, False{}, req_zts, req_addr)), tx_h, log_i, Nat.add(reg_h, delay), delay, req_zts, other_addr, True{})) == 0n : Nat} &
  {M.bres_state(M.bridge_redeem_with_pair(True{}, M.bres_state(M.bridge_unwrap_pair(True{}, M.BState{Nil{}, locked}, tx_h, log_i, reg_h, 1n+ap, False{}, req_zts, req_addr)), tx_h, log_i, Nat.add(reg_h, delay), delay, req_zts, other_addr, True{})) == M.bres_state(M.bridge_unwrap_pair(True{}, M.BState{Nil{}, locked}, tx_h, log_i, reg_h, 1n+ap, False{}, req_zts, req_addr)) : M.BridgeState} &
  {M.bstatus_ok(M.bres_status(M.bridge_redeem_with_pair(True{}, M.bres_state(M.bridge_unwrap_pair(True{}, M.BState{Nil{}, locked}, tx_h, log_i, reg_h, 1n+ap, False{}, req_zts, req_addr)), tx_h, log_i, Nat.add(reg_h, delay), delay, other_zts, req_addr, True{}))) == False{} : Bool} &
  {M.bres_state(M.bridge_redeem_with_pair(True{}, M.bres_state(M.bridge_unwrap_pair(True{}, M.BState{Nil{}, locked}, tx_h, log_i, reg_h, 1n+ap, False{}, req_zts, req_addr)), tx_h, log_i, Nat.add(reg_h, delay), delay, other_zts, req_addr, True{})) == M.bres_state(M.bridge_unwrap_pair(True{}, M.BState{Nil{}, locked}, tx_h, log_i, reg_h, 1n+ap, False{}, req_zts, req_addr)) : M.BridgeState} &
  {M.bstatus_ok(M.bres_status(M.bridge_redeem_with_pair(True{}, M.bres_state(M.bridge_unwrap_pair(True{}, M.BState{Nil{}, locked}, tx_h, log_i, reg_h, 1n+ap, False{}, req_zts, req_addr)), tx_h, log_i, Nat.add(reg_h, delay), delay, req_zts, req_addr, False{}))) == False{} : Bool} &
  {M.bres_paid(M.bridge_redeem_with_pair(True{}, M.bres_state(M.bridge_unwrap_pair(True{}, M.BState{Nil{}, locked}, tx_h, log_i, reg_h, 1n+ap, False{}, req_zts, req_addr)), tx_h, log_i, Nat.add(reg_h, delay), delay, req_zts, req_addr, False{})) == 0n : Nat} &
  {M.bres_state(M.bridge_redeem_with_pair(True{}, M.bres_state(M.bridge_unwrap_pair(True{}, M.BState{Nil{}, locked}, tx_h, log_i, reg_h, 1n+ap, False{}, req_zts, req_addr)), tx_h, log_i, Nat.add(reg_h, delay), delay, req_zts, req_addr, False{})) == M.bres_state(M.bridge_unwrap_pair(True{}, M.BState{Nil{}, locked}, tx_h, log_i, reg_h, 1n+ap, False{}, req_zts, req_addr)) : M.BridgeState}

# 7. Halt and Unhalt cooldown (strict `<` on UnhaltedAt + UnhaltDuration) block actions.
law halt_blocks_actions_including_unhalt_cooldown:
  for +init: Bool
  for +ng: Nat
  for +ua: Nat
  for +ud: Nat
  for +h_cool: Nat
  for +h_after: Nat
  for +orch: Bool
  for +bs: M.BridgeState
  for +tx_h: Nat
  for +log_i: Nat
  for +amt: Nat
  for hcool: {Nat.is_le(h_cool, Nat.add(ua, ud)) == True{} : Bool}
  for hafter: {Nat.is_lt(Nat.add(ua, ud), h_after) == True{} : Bool}
  for hng: {Nat.is_le(5n, ng) == True{} : Bool}
  {M.bridge_can_perform_action(init, ng, True{}, ua, ud, h_after, orch) == False{} : Bool} &
  {M.bridge_can_perform_action(init, ng, False{}, ua, ud, h_cool, orch) == False{} : Bool} &
  {M.bridge_can_perform_action(True{}, ng, False{}, ua, ud, h_after, True{}) == True{} : Bool} &
  {M.bstatus_ok(M.bres_status(M.bridge_unwrap(False{}, bs, tx_h, log_i, h_cool, amt, True{}))) == False{} : Bool} &
  {M.bstatus_ok(M.bres_status(M.bridge_redeem(False{}, bs, tx_h, log_i, h_cool, ud))) == False{} : Bool}

# 8. CanPerformAction refuses fewer than 5 guardians, uninitialized bridge, or uninitialized orchestrator.
law bridge_can_perform_action_requires_min_guardians:
  for +ng: Nat
  for +ua: Nat
  for +ud: Nat
  for +fh: Nat
  for hlt: {Nat.is_lt(ng, 5n) == True{} : Bool}
  {M.bridge_can_perform_action(True{}, ng, False{}, ua, ud, fh, True{}) == False{} : Bool} &
  {M.bridge_can_perform_action(False{}, 5n, False{}, ua, ud, fh, True{}) == False{} : Bool} &
  {M.bridge_can_perform_action(True{}, 5n, False{}, ua, ud, fh, False{}) == False{} : Bool}

# 9. TimeChallenge full lifecycle: starts on first call, refuses <= start + delay,
#    executes strictly after delay, clears hash, and restarts clock on changed paramsHash.
law time_challenge_spec:
  for +hp: Nat
  for +h2p: Nat
  for +start_h: Nat
  for +delay: Nat
  for +h_not_due: Nat
  for +h_due: Nat
  for +fh: Nat
  for hnd: {Nat.is_le(h_not_due, Nat.add(start_h, delay)) == True{} : Bool}
  for hd: {Nat.is_lt(Nat.add(start_h, delay), h_due) == True{} : Bool}
  for hneq: {Nat.is_eq(1n+hp, 1n+h2p) == False{} : Bool}
  {M.tcres_status(M.time_challenge_step(M.CState{0n, 0n}, 1n+hp, delay, start_h)) == M.TCStarted{} : M.TCStatus} &
  {M.tcres_status(M.time_challenge_step(M.tcres_state(M.time_challenge_step(M.CState{0n, 0n}, 1n+hp, delay, start_h)), 1n+hp, delay, h_not_due)) == M.TCNotDue{} : M.TCStatus} &
  {M.tcres_status(M.time_challenge_step(M.tcres_state(M.time_challenge_step(M.tcres_state(M.time_challenge_step(M.CState{0n, 0n}, 1n+hp, delay, start_h)), 1n+hp, delay, h_not_due)), 1n+hp, delay, h_due)) == M.TCExecuted{} : M.TCStatus} &
  {M.cstate_hash(M.tcres_state(M.time_challenge_step(M.tcres_state(M.time_challenge_step(M.tcres_state(M.time_challenge_step(M.CState{0n, 0n}, 1n+hp, delay, start_h)), 1n+hp, delay, h_not_due)), 1n+hp, delay, h_due))) == 0n : Nat} &
  {M.tcres_status(M.time_challenge_step(M.tcres_state(M.time_challenge_step(M.tcres_state(M.time_challenge_step(M.tcres_state(M.time_challenge_step(M.CState{0n, 0n}, 1n+hp, delay, start_h)), 1n+hp, delay, h_not_due)), 1n+hp, delay, h_due)), 1n+hp, delay, 1n+h_due)) == M.TCStarted{} : M.TCStatus} &
  {M.tcres_status(M.time_challenge_step(M.CState{1n+hp, start_h}, 1n+h2p, delay, fh)) == M.TCStarted{} : M.TCStatus} &
  {M.cstate_hash(M.tcres_state(M.time_challenge_step(M.CState{1n+hp, start_h}, 1n+h2p, delay, fh))) == 1n+h2p : Nat} &
  {M.cstate_start(M.tcres_state(M.time_challenge_step(M.CState{1n+hp, start_h}, 1n+h2p, delay, fh))) == fh : Nat}

# 10. PR #359 guard: overflow-safe TimeChallenge check (fh <= start || fh - start <= delay)
#     equals unbounded fh <= start + delay; wired into `time_challenge_step_bounded`, it
#     refuses early execution (returning TCNotDue with CState unchanged) whenever start + delay
#     wraps mod (1+mw) where naive u64 wrap falsely permits execution, while still executing and
#     clearing active_hash once frontier_h > start_h + delay.
law time_challenge_comparison_overflow_safe:
  for +mw: Nat
  for +hp: Nat
  for +fh: Nat
  for +start_h: Nat
  for +delay: Nat
  for +h_due: Nat
  for +fh_w: Nat
  for +sh_w: Nat
  for +dl_w: Nat
  for hsh_lt: {Nat.is_lt(sh_w, 1n+mw) == True{} : Bool}
  for hdl_lt: {Nat.is_lt(dl_w, 1n+mw) == True{} : Bool}
  for hwrap: {Nat.is_le(1n+mw, Nat.add(sh_w, dl_w)) == True{} : Bool}
  for hge: {Nat.is_le(sh_w, fh_w) == True{} : Bool}
  for hdiff: {Nat.is_le(Nat.sub(fh_w, sh_w), dl_w) == True{} : Bool}
  for hdue: {Nat.is_lt(Nat.add(start_h, delay), h_due) == True{} : Bool}
  {M.tc_not_due_safe(fh, start_h, delay) == Nat.is_le(fh, Nat.add(start_h, delay)) : Bool} &
  {Nat.is_lt(Nat.mod(Nat.add(sh_w, dl_w), 1n+mw), fh_w) == True{} : Bool} &
  {M.tc_not_due_u64_wrap(1n+mw, fh_w, sh_w, dl_w) == False{} : Bool} &
  {M.time_challenge_step_bounded(1n+mw, M.CState{1n+hp, sh_w}, 1n+hp, dl_w, fh_w)
   == M.TCOk{M.TCNotDue{}, M.CState{1n+hp, sh_w}} : M.TCRes} &
  {M.time_challenge_step_bounded(1n+mw, M.CState{1n+hp, start_h}, 1n+hp, delay, h_due)
   == M.TCOk{M.TCExecuted{}, M.CState{0n, start_h}} : M.TCRes}

# 11. Guardian emergency proposal requires strict majority (votes > N/2 <=> 2*votes > N), rejecting ties and dual winners.
law guardian_emergency_strict_majority:
  for +n: Nat
  for +v1: Nat
  for +v2: Nat
  for +k: Nat
  for +hn: {Nat.is_le(5n, n) == True{} : Bool}
  for hsum: {Nat.is_le(Nat.add(v1, v2), n) == True{} : Bool}
  {M.guardian_majority_reached(v1, n) == Nat.is_lt(n, Nat.mul(2n, v1)) : Bool} &
  {M.guardian_majority_reached(k, Nat.mul(2n, k)) == False{} : Bool} &
  {Bool.and(M.guardian_majority_reached(v1, n), M.guardian_majority_reached(v2, n)) == False{} : Bool}

# --- LiquidityContract Tuples, 1x..12x Weights, Distribution, Legacy & Post-Spork Update (Laws 12-16) ---

# 12. Post-DP Liquidity tuples enforce exact unwrapped bps sum and element bounds (defeating uint32 wrap).
law liquidity_tuple_10000_bps_exact_post_dp:
  for +zh: Nat
  for +zt: List<&2, Nat>
  for +qh: Nat
  for +qt: List<&2, Nat>
  for +bp: Nat
  for +mc: Nat
  for +hbp_lt: {Nat.is_lt(1n+bp, 1n+mc) == True{} : Bool}
  for hvalid: {M.validate_liquidity_tuples(True{}, zh <> zt, qh <> qt, 1n+bp, 1n+mc) == True{} : Bool}
  {M.validate_liquidity_tuples(True{}, Nil{}, Nil{}, 1n+bp, 1n+mc) == True{} : Bool} &
  {M.sum_list(zh <> zt) == 1n+bp : Nat} &
  {M.all_le(zh <> zt, 1n+bp) == True{} : Bool} &
  {M.validate_liquidity_tuples(True{}, [Nat.add(1n+bp, 1n+mc)], [1n+bp], 1n+bp, 1n+mc) == False{} : Bool} &
  {M.validate_liquidity_tuples(False{}, [Nat.add(1n+bp, 1n+mc)], [1n+bp], 1n+bp, 1n+mc) == True{} : Bool}

# 13. Liquidity stake weights follow exact linear m*amt (1x..12x), +1x per month, monotone, with 1..12 month bounds.
law liquidity_stake_linear_weight_1x_to_12x:
  for +amt1: Nat
  for +amt2: Nat
  for +m1: Nat
  for +m2: Nat
  for +m_ok: Nat
  for +over: Nat
  for ha: {Nat.is_le(amt1, amt2) == True{} : Bool}
  for hm: {Nat.is_le(m1, m2) == True{} : Bool}
  for hm_lo: {Nat.is_le(1n, m_ok) == True{} : Bool}
  for hm_hi: {Nat.is_le(m_ok, 12n) == True{} : Bool}
  {M.liq_weighted_amount(amt1, m1) == Nat.mul(amt1, m1) : Nat} &
  {M.liq_weighted_amount(amt1, 1n+m1) == Nat.add(M.liq_weighted_amount(amt1, m1), amt1) : Nat} &
  {Nat.is_le(M.liq_weighted_amount(amt1, m1), M.liq_weighted_amount(amt2, m2)) == True{} : Bool} &
  {M.liq_months_valid(m_ok) == True{} : Bool} &
  {M.liq_months_valid(0n) == False{} : Bool} &
  {M.liq_months_valid(Nat.add(13n, over)) == False{} : Bool}

# 14. Liquidity pro-rata reward distribution conserves pool budget plus unallocated remainder.
law liquidity_reward_distribution_conserves_pool:
  for +pool: Nat
  for +ws: List<&2, Nat>
  {Nat.is_le(M.sum_list(M.liq_distribute(pool, ws)), pool) == True{} : Bool} &
  {Nat.add(M.sum_list(M.liq_distribute(pool, ws)), M.liq_unallocated_remainder(pool, ws)) == pool : Nat}

# 15. Legacy Liquidity.Update() preserves exact 11th-epoch skip on >= 11 due epochs and pays all <= 10.
law legacy_liquidity_11th_epoch_skip_preserved:
  for +last_ep: Nat
  for +k: Nat
  for +small: Nat
  for hsm: {Nat.is_le(small, 10n) == True{} : Bool}
  {M.lures_last_ep(M.legacy_liq_update(Nat.add(11n, k), last_ep)) == Nat.add(last_ep, 11n) : Nat} &
  {M.lures_paid(M.legacy_liq_update(Nat.add(11n, k), last_ep)) == 10n : Nat} &
  {M.lures_skipped(M.legacy_liq_update(Nat.add(11n, k), last_ep)) == 1n : Nat} &
  {M.lures_emitted_blocks(M.legacy_liq_update(Nat.add(11n, k), last_ep)) == 20n : Nat} &
  {M.lures_paid(M.legacy_liq_update(small, last_ep)) == small : Nat} &
  {M.lures_skipped(M.legacy_liq_update(small, last_ep)) == 0n : Nat}

# 16. Post-spork Liquidity.Update() caps at 1 epoch with 0 skipped, and mints 100% to contract when halted.
law post_spork_liquidity_update_caps_at_1_epoch:
  for +due: Nat
  for +is_halted: Bool
  for +last_ep: Nat
  for +pool: Nat
  for +ws: List<&2, Nat>
  {Nat.is_le(M.psl_paid(M.post_spork_liq_update(due, is_halted, last_ep, pool, ws)), 1n) == True{} : Bool} &
  {M.psl_skipped(M.post_spork_liq_update(due, is_halted, last_ep, pool, ws)) == 0n : Nat} &
  {M.psl_last_ep(M.post_spork_liq_update(due, is_halted, last_ep, pool, ws)) == Nat.add(last_ep, M.psl_paid(M.post_spork_liq_update(due, is_halted, last_ep, pool, ws))) : Nat} &
  {M.psl_user_paid(M.post_spork_liq_update(1n+due, True{}, last_ep, pool, ws)) == 0n : Nat} &
  {M.psl_contract_minted(M.post_spork_liq_update(1n+due, True{}, last_ep, pool, ws)) == pool : Nat}
