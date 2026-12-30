import Base
import ../common/arith.bend as Arith
import ./model.bend as M

# Phase 4A Formal Laws (`ledger` — 17 non-vacuous universal laws matching spec/09 §3.5
# plus cross-cutting consensus guarantees: hardening-off legacy equivalence,
# composed verifier soundness, and Token.Burn underflow guard).
# Every claim here is open and must be constructively proven in PROOF.bend
# (zero @unsafe, zero ?TODO, passing --check-only).

# =============================================================================
# Group A: Dual-Ledger Value Conservation, Send Lifecycle & Contiguity (Laws 1-4)
# =============================================================================

# Law 1: No value is ever created or destroyed by any send, momentum confirmation,
# receive (strict or legacy), embedded receive (deposit, method ok, user/contract
# rollback refund, zero-amount rollback, or pre-spork stall), or arbitrary sequence
# of interleaved transitions; and any accepted receive came from an admissible
# confirmed unreceived send transferring exact `amt` from in-flight to recipient.
law no_value_created:
  for +l: M.Ledger
  for +step: M.LedgerStep
  for +steps: List<&2, M.LedgerStep>
  for +recv: Nat
  for +sid: Nat
  for +h: Nat
  for +strict: Bool
  {M.ledger_total_value(M.apply_step(step, l)) == M.ledger_total_value(l) : Nat}
  & {M.ledger_total_value(M.apply_steps(steps, l)) == M.ledger_total_value(l) : Nat}
  & ({M.lsr_status(M.ledger_receive(l, recv, sid, h, strict)) == M.LOk{} : M.LedgerStatus} ->
     {Nat.is_eq(h, 1n+M.acct_height(l, recv)) == True{} : Bool}
     & {M.maybe_send_admissible(M.find_send(l, sid), recv, strict) == True{} : Bool}
     & {M.acct_balance(M.lsr_ledger(M.ledger_receive(l, recv, sid, h, strict)), recv) ==
        Nat.add(M.acct_balance(l, recv), M.maybe_send_amount(M.find_send(l, sid))) : Nat}
     & {Nat.add(M.maybe_send_amount(M.find_send(l, sid)),
          M.sum_unreceived(M.ledger_sends(M.lsr_ledger(M.ledger_receive(l, recv, sid, h, strict))))) ==
        M.sum_unreceived(M.ledger_sends(l)) : Nat}
     & {M.ledger_total_value(M.lsr_ledger(M.ledger_receive(l, recv, sid, h, strict))) ==
        M.ledger_total_value(l) : Nat})

# Law 2: Overspend is always refused and leaves the entire ledger unchanged.
law overspend_refused:
  for +l: M.Ledger
  for +from: Nat
  for +to: Nat
  for +amt: Nat
  for hlt: {Nat.is_lt(M.acct_balance(l, from), amt) == True{} : Bool}
  {M.ledger_send(l, from, to, amt, 1n+M.acct_height(l, from)) ==
   M.LRes{M.LErrInsufficientBalance{}, l} : M.LStepRes}

# Law 3: A valid send debits sender balance, advances height by 1, and records
# an unconfirmed, unreceived in-flight send at next_id.
law send_debits_and_enqueues_unconfirmed:
  for +l: M.Ledger
  for +from: Nat
  for +to: Nat
  for +amt: Nat
  for hle: {Nat.is_le(amt, M.acct_balance(l, from)) == True{} : Bool}
  {M.lsr_status(M.ledger_send(l, from, to, amt, 1n+M.acct_height(l, from))) == M.LOk{} : M.LedgerStatus}
  & {M.acct_balance(M.lsr_ledger(M.ledger_send(l, from, to, amt, 1n+M.acct_height(l, from))), from) ==
     Nat.sub(M.acct_balance(l, from), amt) : Nat}
  & {M.acct_height(M.lsr_ledger(M.ledger_send(l, from, to, amt, 1n+M.acct_height(l, from))), from) ==
     1n+M.acct_height(l, from) : Nat}
  & {M.find_send(M.lsr_ledger(M.ledger_send(l, from, to, amt, 1n+M.acct_height(l, from))), M.ledger_next_id(l)) ==
     Some{M.SRec{M.ledger_next_id(l), from, to, amt, False{}, False{}}} : Maybe<&2, M.SendRec>}

# Law 4: Both send and receive enforce strict 1 + height account-chain contiguity
# and leave ledger state completely unchanged on any height gap or replay.
law account_chain_strict_height_contiguity:
  for +l: M.Ledger
  for +from: Nat
  for +to: Nat
  for +amt: Nat
  for +recv: Nat
  for +sid: Nat
  for +h: Nat
  for +strict: Bool
  ({Nat.is_eq(h, 1n+M.acct_height(l, from)) == False{} : Bool} ->
   {M.ledger_send(l, from, to, amt, h) == M.LRes{M.LErrHeightContig{}, l} : M.LStepRes})
  & ({Nat.is_eq(h, 1n+M.acct_height(l, recv)) == False{} : Bool} ->
     {M.ledger_receive(l, recv, sid, h, strict) == M.LRes{M.LErrHeightContig{}, l} : M.LStepRes})

# =============================================================================
# Group B: Receive Admission Soundness-Core, Momentum & Credits (Laws 5-7)
# =============================================================================

# Law 5: Complete iff characterization of `ledger_receive` admission:
# accepted (LOk) iff height is contiguous, send exists, send is confirmed,
# not yet received, and addressee is permitted under the mainnet
# ReceiverMismatchEnforcementHeight gate; zero state mutation on refusal;
# exact error codes (LErrFromMissing, LErrUnconfirmed, LErrReceiverMismatch,
# LErrAlreadyReceived); and double-receive is always refused.
law receive_admission_iff:
  for +l: M.Ledger
  for +recv: Nat
  for +recv2: Nat
  for +sid: Nat
  for +h: Nat
  for +chain_id: Nat
  for +frontier_h: Nat
  for +gate_h: Nat
  for +strict: Bool
  for +strict2: Bool
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +rcvd: Bool
  {M.ledger_status_eq(
     M.lsr_status(M.ledger_receive(l, recv, sid, h, M.strict_addressee_enforced(chain_id, frontier_h, gate_h))),
     M.LOk{}) ==
   M.recv_admitted_spec(l, recv, sid, h, Bool.not(Bool.and(Nat.is_eq(chain_id, 1n), Nat.is_lt(frontier_h, gate_h)))) : Bool}
  & ({M.recv_admitted_spec(l, recv, sid, h, strict) == False{} : Bool} ->
     {M.lsr_ledger(M.ledger_receive(l, recv, sid, h, strict)) == l : M.Ledger})
  & ({Nat.is_eq(chain_id, 1n) == False{} : Bool} ->
     {M.strict_addressee_enforced(chain_id, frontier_h, gate_h) == True{} : Bool})
  & ({Nat.is_le(gate_h, frontier_h) == True{} : Bool} ->
     {M.strict_addressee_enforced(chain_id, frontier_h, gate_h) == True{} : Bool})
  & ({Nat.is_eq(chain_id, 1n) == True{} : Bool} ->
     {Nat.is_lt(frontier_h, gate_h) == True{} : Bool} ->
     {M.strict_addressee_enforced(chain_id, frontier_h, gate_h) == False{} : Bool})
  & ({M.find_send(l, sid) == None{} : Maybe<&2, M.SendRec>} ->
     {M.ledger_receive(l, recv, sid, 1n+M.acct_height(l, recv), strict) ==
      M.LRes{M.LErrFromMissing{}, l} : M.LStepRes})
  & ({M.find_send(l, sid) == Some{M.SRec{sid, fr, to, amt, False{}, rcvd}} : Maybe<&2, M.SendRec>} ->
     {M.ledger_receive(l, recv, sid, 1n+M.acct_height(l, recv), strict) ==
      M.LRes{M.LErrUnconfirmed{}, l} : M.LStepRes})
  & ({M.find_send(l, sid) == Some{M.SRec{sid, fr, to, amt, True{}, rcvd}} : Maybe<&2, M.SendRec>} ->
     {Nat.is_eq(recv, to) == False{} : Bool} ->
     {M.ledger_receive(l, recv, sid, 1n+M.acct_height(l, recv), True{}) ==
      M.LRes{M.LErrReceiverMismatch{}, l} : M.LStepRes})
  & ({M.find_send(l, sid) == Some{M.SRec{sid, fr, to, amt, True{}, True{}}} : Maybe<&2, M.SendRec>} ->
     {M.recv_addressee_ok(strict, recv, to) == True{} : Bool} ->
     {M.ledger_receive(l, recv, sid, 1n+M.acct_height(l, recv), strict) ==
      M.LRes{M.LErrAlreadyReceived{}, l} : M.LStepRes})
  & ({M.find_send(l, sid) == Some{M.SRec{sid, fr, to, amt, True{}, False{}}} : Maybe<&2, M.SendRec>} ->
     {M.recv_addressee_ok(strict, recv, to) == True{} : Bool} ->
     {M.lsr_ledger(M.ledger_receive(
        M.lsr_ledger(M.ledger_receive(l, recv, sid, 1n+M.acct_height(l, recv), strict)),
        recv2, sid,
        1n+M.acct_height(M.lsr_ledger(M.ledger_receive(l, recv, sid, 1n+M.acct_height(l, recv), strict)), recv2),
        strict2)) ==
      M.lsr_ledger(M.ledger_receive(l, recv, sid, 1n+M.acct_height(l, recv), strict)) : M.Ledger}
     & ({M.recv_addressee_ok(strict2, recv2, to) == True{} : Bool} ->
        {M.ledger_receive(
           M.lsr_ledger(M.ledger_receive(l, recv, sid, 1n+M.acct_height(l, recv), strict)),
           recv2, sid,
           1n+M.acct_height(M.lsr_ledger(M.ledger_receive(l, recv, sid, 1n+M.acct_height(l, recv), strict)), recv2),
           strict2) ==
         M.LRes{M.LErrAlreadyReceived{},
           M.lsr_ledger(M.ledger_receive(l, recv, sid, 1n+M.acct_height(l, recv), strict))} : M.LStepRes}))

# Law 6: Momentum confirmation only sets confirmed=True on listed sends; it never
# alters any account balance, account height, received flag, or total ledger value.
law momentum_only_confirms:
  for +l: M.Ledger
  for +ids: List<&2, Nat>
  for +a: Nat
  for +sid: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +conf: Bool
  for +rcvd: Bool
  {M.acct_balance(M.confirm_momentum(l, ids), a) == M.acct_balance(l, a) : Nat}
  & {M.acct_height(M.confirm_momentum(l, ids), a) == M.acct_height(l, a) : Nat}
  & {M.ledger_total_value(M.confirm_momentum(l, ids)) == M.ledger_total_value(l) : Nat}
  & ({M.find_send(l, sid) == Some{M.SRec{sid, fr, to, amt, conf, rcvd}} : Maybe<&2, M.SendRec>} ->
     {M.find_send(M.confirm_momentum(l, [sid]), sid) ==
      Some{M.SRec{sid, fr, to, amt, True{}, rcvd}} : Maybe<&2, M.SendRec>})

# Law 7: A valid strict receive credits the exact amount to addressee, advances
# addressee height by 1, and leaves every other account untouched.
law receive_credits_addressee_and_advances_height:
  for +l: M.Ledger
  for +sid: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +other: Nat
  for hfind: {M.find_send(l, sid) == Some{M.SRec{sid, fr, to, amt, True{}, False{}}} : Maybe<&2, M.SendRec>}
  {M.lsr_status(M.ledger_receive(l, to, sid, 1n+M.acct_height(l, to), True{})) == M.LOk{} : M.LedgerStatus}
  & {M.acct_balance(M.lsr_ledger(M.ledger_receive(l, to, sid, 1n+M.acct_height(l, to), True{})), to) ==
     Nat.add(M.acct_balance(l, to), amt) : Nat}
  & {M.acct_height(M.lsr_ledger(M.ledger_receive(l, to, sid, 1n+M.acct_height(l, to), True{})), to) ==
     1n+M.acct_height(l, to) : Nat}
  & ({Nat.is_eq(other, to) == False{} : Bool} ->
     {M.acct_balance(M.lsr_ledger(M.ledger_receive(l, to, sid, 1n+M.acct_height(l, to), True{})), other) ==
      M.acct_balance(l, other) : Nat}
     & {M.acct_height(M.lsr_ledger(M.ledger_receive(l, to, sid, 1n+M.acct_height(l, to), True{})), other) ==
        M.acct_height(l, other) : Nat})

# =============================================================================
# Group C: EmbeddedRefundSpork Deposit & Rollback Refund (Laws 8-11)
# =============================================================================

# Law 8: Post-EmbeddedRefundSpork, contract-to-contract empty-data refund sends
# deposit directly into the recipient contract balance with zero descendants.
law embedded_refund_spork_deposits_empty_contract_send:
  for +method_ok: Bool
  for +amt: Nat
  {M.embedded_receive_outcome(True{}, True{}, True{}, method_ok, amt) == M.EmbDeposited{amt} : M.EmbOutcome}

# Law 9: Pre-EmbeddedRefundSpork, a positive-amount contract-to-contract empty-data
# send hits ErrContractMethodNotFound on rollback applySend and stalls the mailbox.
law pre_spork_empty_contract_refund_stalls_mailbox:
  for +method_ok: Bool
  for +ap: Nat
  {M.embedded_receive_outcome(False{}, True{}, True{}, method_ok, 1n+ap) == M.EmbStalled{} : M.EmbOutcome}

# Law 10: Failed contract calls from user senders refund positive amounts via
# ContractSend both pre- and post-spork (and emit no refund when amount == 0).
law rollback_refunds_user_sender_both_eras:
  for +refund_spork: Bool
  for +data_empty: Bool
  for +ap: Nat
  {M.embedded_receive_outcome(refund_spork, False{}, data_empty, False{}, 1n+ap) == M.EmbRefundUser{1n+ap} : M.EmbOutcome}
  & {M.embedded_receive_outcome(refund_spork, False{}, data_empty, False{}, 0n) == M.EmbRollbackNoRefund{} : M.EmbOutcome}

# Law 11: Failed non-empty contract-to-contract calls with amount > 0 refund cleanly
# via applyTransfer post-EmbeddedRefundSpork and stall pre-EmbeddedRefundSpork.
law rollback_refunds_embedded_sender_only_post_spork:
  for +ap: Nat
  {M.embedded_receive_outcome(True{}, True{}, False{}, False{}, 1n+ap) == M.EmbRefundContract{1n+ap} : M.EmbOutcome}
  & {M.embedded_receive_outcome(False{}, True{}, False{}, False{}, 1n+ap) == M.EmbStalled{} : M.EmbOutcome}

# =============================================================================
# Group D: Recovery Binary Search, Token.Burn MA & Height Monotonicity (Laws 12-14)
# =============================================================================

# Law 12: Complete specification of recovery height binary search:
# spork_active_at is strictly False at height 1; returns None on empty range or
# inactive frontier; otherwise returns Some{r} with lo <= r <= hi, active at r,
# and inactive for every x in [lo, r).
law recovery_bsearch_spec:
  for +sp: M.SporkSchedule
  for +lo: Nat
  for +hi: Nat
  for +x: Nat
  {M.spork_active_at(sp, 1n) == False{} : Bool}
  & ({Nat.is_lt(hi, lo) == True{} : Bool} ->
     {M.recovery_height_bsearch(sp, lo, hi) == None{} : Maybe<&2, Nat>})
  & ({M.spork_active_at(sp, hi) == False{} : Bool} ->
     {M.recovery_height_bsearch(sp, lo, hi) == None{} : Maybe<&2, Nat>})
  & ({Nat.is_le(lo, hi) == True{} : Bool} ->
     {M.spork_active_at(sp, hi) == True{} : Bool} ->
     {M.recovery_height_bsearch(sp, lo, hi) == Some{M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi)} : Maybe<&2, Nat>}
     & {Nat.is_le(lo, M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi)) == True{} : Bool}
     & {Nat.is_le(M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi), hi) == True{} : Bool}
     & {M.spork_active_at(sp, M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi)) == True{} : Bool}
     & ({Nat.is_le(lo, x) == True{} : Bool} ->
        {Nat.is_lt(x, M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi)) == True{} : Bool} ->
        {M.spork_active_at(sp, x) == False{} : Bool}))

# Law 13: ContractReceive MA validation always accepts ma == sendConfHeight, and
# accepts the recovery height ONLY for pre-spork embedded Token.Burn() calls.
law token_burn_recovery_ma_accepts_only_earliest_for_pre_spork_embedded_burn:
  for +sp: M.SporkSchedule
  for +is_emb_sender: Bool
  for +is_token_burn: Bool
  for +send_conf_h: Nat
  for +frontier_h: Nat
  for +ma_h: Nat
  {M.contract_receive_ma_valid(sp, is_emb_sender, is_token_burn, send_conf_h, frontier_h, send_conf_h) == True{} : Bool}
  & ({Nat.is_eq(ma_h, send_conf_h) == False{} : Bool} ->
     {is_token_burn == False{} : Bool} ->
     {M.contract_receive_ma_valid(sp, is_emb_sender, is_token_burn, send_conf_h, frontier_h, ma_h) == False{} : Bool})
  & ({Nat.is_eq(ma_h, send_conf_h) == False{} : Bool} ->
     {is_emb_sender == False{} : Bool} ->
     {M.contract_receive_ma_valid(sp, is_emb_sender, is_token_burn, send_conf_h, frontier_h, ma_h) == False{} : Bool})
  & ({Nat.is_eq(ma_h, send_conf_h) == False{} : Bool} ->
     {M.spork_active_at(sp, send_conf_h) == True{} : Bool} ->
     {M.contract_receive_ma_valid(sp, is_emb_sender, is_token_burn, send_conf_h, frontier_h, ma_h) == False{} : Bool})
  & ({M.spork_active_at(sp, send_conf_h) == False{} : Bool} ->
     {Nat.is_le(send_conf_h, frontier_h) == True{} : Bool} ->
     {M.spork_active_at(sp, frontier_h) == True{} : Bool} ->
     {M.contract_receive_ma_valid(sp, True{}, True{}, send_conf_h, frontier_h, M.bsearch_go(Nat.sub(frontier_h, send_conf_h), sp, send_conf_h, frontier_h)) == True{} : Bool})

# Law 14: Account heights are monotonically non-decreasing across arbitrary
# interleaved step sequences (sends, confirms, receives, and embedded receives),
# and embedded receives enforce exact descendant-inclusive parent height:
# +1 for deposits (0 descendants) and +2 for refunding rollbacks (1 refund
# ContractSend descendant at cur_h+1 + parent ContractReceive at cur_h+2),
# rejecting any mismatched parent height without mutating the ledger.
law account_heights_monotone:
  for +steps: List<&2, M.LedgerStep>
  for +l: M.Ledger
  for +a: Nat
  for +sid: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +ap: Nat
  for +h: Nat
  for +rsp: Bool
  for +demp: Bool
  {Nat.is_le(M.acct_height(l, a), M.acct_height(M.apply_steps(steps, l), a)) == True{} : Bool}
  & ({M.find_send(l, sid) == Some{M.SRec{sid, fr, to, amt, True{}, False{}}} : Maybe<&2, M.SendRec>} ->
     {M.acct_height(M.ledger_emb_receive(l, to, sid, 1n+M.acct_height(l, to), True{}, True{}, True{}, True{}, False{}), to) ==
      1n+M.acct_height(l, to) : Nat}
     & ({Nat.is_eq(h, 1n+M.acct_height(l, to)) == False{} : Bool} ->
        {M.ledger_emb_receive(l, to, sid, h, True{}, True{}, True{}, True{}, False{}) == l : M.Ledger}))
  & ({M.find_send(l, sid) == Some{M.SRec{sid, fr, to, 1n+ap, True{}, False{}}} : Maybe<&2, M.SendRec>} ->
     {M.acct_height(M.ledger_emb_receive(l, to, sid, 2n+M.acct_height(l, to), True{}, rsp, False{}, demp, False{}), to) ==
      2n+M.acct_height(l, to) : Nat}
     & ({Nat.is_eq(h, 2n+M.acct_height(l, to)) == False{} : Bool} ->
        {M.ledger_emb_receive(l, to, sid, h, True{}, rsp, False{}, demp, False{}) == l : M.Ledger})
     & {M.acct_height(M.ledger_emb_receive(l, to, sid, 2n+M.acct_height(l, to), True{}, True{}, True{}, False{}, False{}), to) ==
        2n+M.acct_height(l, to) : Nat}
     & ({Nat.is_eq(h, 2n+M.acct_height(l, to)) == False{} : Bool} ->
        {M.ledger_emb_receive(l, to, sid, h, True{}, True{}, True{}, False{}, False{}) == l : M.Ledger}))

# =============================================================================
# Group E: Cross-Cutting Consensus Guarantees (Laws 15-17)
# =============================================================================

# Law 15: Hardening-Off Legacy Equivalence — when spork gates are off,
# every spork-gated protocol rule matches the independent frozen v0.0.10 legacy
# semantics identically (including Bridge.Redeem method unavailability
# pre-BridgeAndLiquiditySpork); turning each spork on genuinely diverges across
# all 7 spork-gated rules, and active Bridge.Redeem strictly requires
# (TokenStandard, TokenAddress) + Redeemable. (Token.Burn underflow is enforced
# unconditionally on dev without a spork gate and is proved in Law 17.)
law hardening_off_equals_legacy_step:
  for +r: M.HardeningRule
  for +ap: Nat
  for +k: Nat
  for +now: Nat
  for +settled: Nat
  for +live: Nat
  for +redeemable: Bool
  {M.gated_step(False{}, r) == M.frozen_legacy_v0010_step(r) : M.RuleOutcome}
  & {M.rule_outcome_eq(
       M.gated_step(True{}, M.RuleEmbeddedRefund{True{}, True{}, False{}, 1n+ap}),
       M.frozen_legacy_v0010_step(M.RuleEmbeddedRefund{True{}, True{}, False{}, 1n+ap})) == False{} : Bool}
  & {M.rule_outcome_eq(
       M.gated_step(True{}, M.RulePowTarget{8n, 12n, 6n}),
       M.frozen_legacy_v0010_step(M.RulePowTarget{8n, 12n, 6n})) == False{} : Bool}
  & {M.rule_outcome_eq(
       M.gated_step(True{}, M.RuleRecency{False{}, True{}, True{}}),
       M.frozen_legacy_v0010_step(M.RuleRecency{False{}, True{}, True{}})) == False{} : Bool}
  & {M.rule_outcome_eq(
       M.gated_step(True{}, M.RuleHtlcSendLen{256n+k}),
       M.frozen_legacy_v0010_step(M.RuleHtlcSendLen{256n+k})) == False{} : Bool}
  & {M.rule_outcome_eq(
       M.gated_step(True{}, M.RuleStakeCancelRepeat{now}),
       M.frozen_legacy_v0010_step(M.RuleStakeCancelRepeat{now})) == False{} : Bool}
  & ({Nat.is_eq(settled, live) == False{} : Bool} ->
     {M.rule_outcome_eq(
        M.gated_step(True{}, M.RuleEpochTerms{settled, live}),
        M.frozen_legacy_v0010_step(M.RuleEpochTerms{settled, live})) == False{} : Bool})
  & {M.rule_outcome_eq(
       M.gated_step(True{}, M.RuleBridgeRedeemPair{True{}, True{}, True{}}),
       M.frozen_legacy_v0010_step(M.RuleBridgeRedeemPair{True{}, True{}, True{}})) == False{} : Bool}
  & {M.gated_step(True{}, M.RuleBridgeRedeemPair{True{}, True{}, True{}}) == M.ROBridgeRedeem{True{}} : M.RuleOutcome}
  & {M.gated_step(True{}, M.RuleBridgeRedeemPair{True{}, False{}, redeemable}) == M.ROBridgeRedeem{False{}} : M.RuleOutcome}
  & {M.gated_step(True{}, M.RuleBridgeRedeemPair{False{}, True{}, redeemable}) == M.ROBridgeRedeem{False{}} : M.RuleOutcome}
  & {M.gated_step(True{}, M.RuleBridgeRedeemPair{True{}, True{}, False{}}) == M.ROBridgeRedeem{False{}} : M.RuleOutcome}

# Law 16: Composed Verifier Soundness — whenever `verify_block` accepts a block
# yielding `l_next`, signer height advances strictly by 1, plasma is within cap,
# PoW target is met if required, acknowledgement canonicality ALWAYS holds
# (Step 7 momentumAcknowledged — even pre-DP and for embedded blocks), recency
# holds if enforced (Step 9 acknowledgementRecency — post-DP non-embedded), and
# total ledger value is strictly conserved. Non-canonical acknowledgements are
# always rejected, while pre-DP and embedded blocks with canonical acknowledgements
# remain exempt from recency.
law verify_accept_implies_invariants:
  for +l: M.Ledger
  for +blk: M.VerifierBlock
  for +plasma_cap: Nat
  for +pow_req: Bool
  for +pow_target: Nat
  for +dp_on: Bool
  for +canon_ok: Bool
  for +ma_recent: Bool
  for +l_next: M.Ledger
  ({M.verify_block(l, blk, plasma_cap, pow_req, pow_target, dp_on, canon_ok, ma_recent) ==
    M.VAccept{l_next} : M.VerifyRes} ->
   {M.acct_height(l_next, M.vblk_signer(blk)) == 1n+M.acct_height(l, M.vblk_signer(blk)) : Nat}
   & {Nat.is_le(M.vblk_plasma(blk), plasma_cap) == True{} : Bool}
   & ({pow_req == True{} : Bool} ->
      {Nat.is_le(pow_target, M.vblk_pow_val(blk)) == True{} : Bool})
   & {canon_ok == True{} : Bool}
   & ({dp_on == True{} : Bool} ->
      {M.vblk_is_emb(blk) == False{} : Bool} ->
      {ma_recent == True{} : Bool})
   & {M.ledger_total_value(l_next) == M.ledger_total_value(l) : Nat})
  & {M.verify_block(l, blk, plasma_cap, pow_req, pow_target, dp_on, False{}, ma_recent) == M.VReject{} : M.VerifyRes}
  & {M.verify_block(l, blk, plasma_cap, pow_req, pow_target, False{}, True{}, False{}) ==
     M.verify_block(l, blk, plasma_cap, pow_req, pow_target, False{}, True{}, True{}) : M.VerifyRes}
  & ({M.vblk_is_emb(blk) == True{} : Bool} ->
     {M.verify_block(l, blk, plasma_cap, pow_req, pow_target, dp_on, True{}, False{}) ==
      M.verify_block(l, blk, plasma_cap, pow_req, pow_target, dp_on, True{}, True{}) : M.VerifyRes})

# Law 17: Token.Burn() Supply Underflow Guard (PR #359) — refuses burns exceeding
# total_supply (and max_supply for non-mintable tokens) without changing supplies;
# on acceptance, burned + remaining == original supply with zero underflow.
law token_burn_no_underflow:
  for +total_supply: Nat
  for +max_supply: Nat
  for +is_mintable: Bool
  for +burn_amt: Nat
  ({Nat.is_lt(total_supply, burn_amt) == True{} : Bool} ->
   {M.token_burn(total_supply, max_supply, is_mintable, burn_amt) ==
    M.TBRes{M.TBErrUnderflow{}, total_supply, max_supply} : M.TokenBurnRes})
  & ({Nat.is_lt(max_supply, burn_amt) == True{} : Bool} ->
     {M.token_burn(total_supply, max_supply, False{}, burn_amt) ==
      M.TBRes{M.TBErrUnderflow{}, total_supply, max_supply} : M.TokenBurnRes})
  & ({M.tb_status(M.token_burn(total_supply, max_supply, is_mintable, burn_amt)) == M.TBOk{} : M.TokenBurnStatus} ->
     {Nat.add(M.tb_total_supply(M.token_burn(total_supply, max_supply, is_mintable, burn_amt)), burn_amt) ==
      total_supply : Nat}
     & ({is_mintable == False{} : Bool} ->
        {Nat.add(M.tb_max_supply(M.token_burn(total_supply, max_supply, is_mintable, burn_amt)), burn_amt) ==
         max_supply : Nat})
     & ({is_mintable == True{} : Bool} ->
        {M.tb_max_supply(M.token_burn(total_supply, max_supply, is_mintable, burn_amt)) ==
         max_supply : Nat}))
  & ({Nat.is_le(burn_amt, total_supply) == True{} : Bool} ->
     {M.tb_status(M.token_burn(total_supply, max_supply, True{}, burn_amt)) == M.TBOk{} : M.TokenBurnStatus})
  & ({Nat.is_le(burn_amt, total_supply) == True{} : Bool} ->
     {Nat.is_le(burn_amt, max_supply) == True{} : Bool} ->
     {M.tb_status(M.token_burn(total_supply, max_supply, False{}, burn_amt)) == M.TBOk{} : M.TokenBurnStatus})
