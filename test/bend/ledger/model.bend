import Base
import ../common/arith.bend as Arith

# Phase 4A formal model (`ledger` — spec/09 §3.5, spec/05 §1.3, §3.1, §4):
#   1. Zenon Dual-Ledger State Machine (Send, Momentum Confirm, Receive):
#      - Exact value conservation (sum of balances + sum of unreceived sends)
#      - Overspend refusal, receive-once, confirmation-before-receive
#      - Mainnet 10,109,240 addressee gate (`strict` parameter + gate predicate)
#      - Momentum-only confirmation & strict `1 + height` account contiguity
#   2. EmbeddedRefundSpork Contract-to-Contract Empty-Data Deposit & Rollback:
#      - Post-spork contract-to-contract empty-data deposit (0 descendants)
#      - Pre-spork contract-to-contract empty-data & rollback stall
#      - User-sender rollback refund (both eras) & post-spork contract rollback refund
#   3. Token.Burn() Recovery Height Binary Search (`EmbeddedRefundRecoveryHeight`):
#      - Structurally terminating binary search over [sendConfHeight .. frontier]
#      - Exact minimality & height-1 spork inactivity
# Zero @unsafe, zero ?TODO, zero mutual recursion, strict left-to-right structural termination.

# =============================================================================
# 1. Shared Helpers
# =============================================================================

def bool_eq(a: Bool, b: Bool) -> Bool:
  match a b:
    case True{} True{}:
      True{}
    case False{} False{}:
      True{}
    case _ _:
      False{}

def nat_max_step(le: Bool, a: Nat, b: Nat) -> Nat:
  match le:
    case True{}:
      b
    case False{}:
      a

def nat_max(+a: Nat, +b: Nat) -> Nat:
  nat_max_step(Nat.is_le(a, b), a, b)

def maybe_nat_eq(a: Maybe<&2, Nat>, b: Maybe<&2, Nat>) -> Bool:
  match a b:
    case None{} None{}:
      True{}
    case Some{x} Some{y}:
      Nat.is_eq(x, y)
    case _ _:
      False{}

def pick_nat(hit: Bool, v: Nat, fallback: Nat) -> Nat:
  match hit:
    case True{}:
      v
    case False{}:
      fallback

# =============================================================================
# 2. Dual-Ledger Accounts, In-Flight Sends & Value Conservation
# =============================================================================

type Acct is Data:
  AcctRec{addr: Nat, balance: Nat, height: Nat}

type SendRec is Data:
  SRec{
    id: Nat,
    from: Nat,
    to: Nat,
    amount: Nat,
    confirmed: Bool,
    received: Bool
  }

type Ledger is Data:
  Led{
    accts: List<&2, Acct>,
    sends: List<&2, SendRec>,
    next_id: Nat
  }

type LedgerStatus is Data:
  LOk{}
  LErrInsufficientBalance{}
  LErrHeightContig{}
  LErrFromMissing{}
  LErrUnconfirmed{}
  LErrAlreadyReceived{}
  LErrReceiverMismatch{}

type LStepRes is Data:
  LRes{status: LedgerStatus, ledger: Ledger}

type LedgerStep is Data:
  StepSend{from: Nat, to: Nat, amount: Nat, height: Nat}
  StepConfirm{ids: List<&2, Nat>}
  StepReceive{receiver: Nat, send_id: Nat, height: Nat, strict: Bool}
  StepEmbReceive{
    receiver: Nat,
    send_id: Nat,
    height: Nat,
    strict: Bool,
    refund_spork: Bool,
    sender_is_emb: Bool,
    data_empty: Bool,
    method_ok: Bool
  }

def lsr_status(r: LStepRes) -> LedgerStatus:
  match r:
    case LRes{st, _}:
      st

def lsr_ledger(r: LStepRes) -> Ledger:
  match r:
    case LRes{_, l}:
      l

def ledger_status_eq(a: LedgerStatus, b: LedgerStatus) -> Bool:
  match a b:
    case LOk{} LOk{}:
      True{}
    case LErrInsufficientBalance{} LErrInsufficientBalance{}:
      True{}
    case LErrHeightContig{} LErrHeightContig{}:
      True{}
    case LErrFromMissing{} LErrFromMissing{}:
      True{}
    case LErrUnconfirmed{} LErrUnconfirmed{}:
      True{}
    case LErrAlreadyReceived{} LErrAlreadyReceived{}:
      True{}
    case LErrReceiverMismatch{} LErrReceiverMismatch{}:
      True{}
    case _ _:
      False{}

def send_rec_eq(a: SendRec, b: SendRec) -> Bool:
  match a b:
    case SRec{id1, f1, t1, a1, c1, r1} SRec{id2, f2, t2, a2, c2, r2}:
      Bool.and(Nat.is_eq(id1, id2),
        Bool.and(Nat.is_eq(f1, f2),
          Bool.and(Nat.is_eq(t1, t2),
            Bool.and(Nat.is_eq(a1, a2),
              Bool.and(bool_eq(c1, c2), bool_eq(r1, r2))))))

def maybe_send_eq(a: Maybe<&2, SendRec>, b: Maybe<&2, SendRec>) -> Bool:
  match a b:
    case None{} None{}:
      True{}
    case Some{x} Some{y}:
      send_rec_eq(x, y)
    case _ _:
      False{}

def empty_ledger() -> Ledger:
  Led{Nil{}, Nil{}, 0n}

def ledger_next_id(l: Ledger) -> Nat:
  match l:
    case Led{_, _, nid}:
      nid

# Account lookups & first-match updates (preserving total sum unconditionally)
def accts_get_bal(xs: List<&2, Acct>, +a: Nat) -> Nat:
  match xs:
    case Nil{}:
      0n
    case AcctRec{ea, eb, _} <> rest:
      pick_nat(Nat.is_eq(ea, a), eb, accts_get_bal(rest, a))

def accts_get_height(xs: List<&2, Acct>, +a: Nat) -> Nat:
  match xs:
    case Nil{}:
      0n
    case AcctRec{ea, _, eh} <> rest:
      pick_nat(Nat.is_eq(ea, a), eh, accts_get_height(rest, a))

def acct_balance(l: Ledger, a: Nat) -> Nat:
  match l:
    case Led{accts, _, _}:
      accts_get_bal(accts, a)

def acct_height(l: Ledger, a: Nat) -> Nat:
  match l:
    case Led{accts, _, _}:
      accts_get_height(accts, a)

def accts_debit_step(
  hit: Bool,
  ea: Nat,
  eb: Nat,
  eh: Nat,
  amt: Nat,
  bump_h: Bool,
  rest: List<&2, Acct>,
  rec: List<&2, Acct>
) -> List<&2, Acct>:
  match hit bump_h:
    case True{} True{}:
      AcctRec{ea, Nat.sub(eb, amt), 1n+eh} <> rest
    case True{} False{}:
      AcctRec{ea, Nat.sub(eb, amt), eh} <> rest
    case False{} _:
      AcctRec{ea, eb, eh} <> rec

def accts_debit_go(xs: List<&2, Acct>, +a: Nat, +amt: Nat, +bump_h: Bool) -> List<&2, Acct>:
  match xs:
    case Nil{}:
      match bump_h:
        case True{}:
          [AcctRec{a, 0n, 1n}]
        case False{}:
          Nil{}
    case AcctRec{+ea, +eb, +eh} <> +rest:
      accts_debit_step(Nat.is_eq(ea, a), ea, eb, eh, amt, bump_h, rest, accts_debit_go(rest, a, amt, bump_h))

def accts_credit_step(
  hit: Bool,
  ea: Nat,
  eb: Nat,
  eh: Nat,
  amt: Nat,
  bump_h: Bool,
  rest: List<&2, Acct>,
  rec: List<&2, Acct>
) -> List<&2, Acct>:
  match hit bump_h:
    case True{} True{}:
      AcctRec{ea, Nat.add(eb, amt), 1n+eh} <> rest
    case True{} False{}:
      AcctRec{ea, Nat.add(eb, amt), eh} <> rest
    case False{} _:
      AcctRec{ea, eb, eh} <> rec

def accts_credit_go(xs: List<&2, Acct>, +a: Nat, +amt: Nat, +bump_h: Bool) -> List<&2, Acct>:
  match xs:
    case Nil{}:
      match bump_h:
        case True{}:
          [AcctRec{a, amt, 1n}]
        case False{}:
          [AcctRec{a, amt, 0n}]
    case AcctRec{+ea, +eb, +eh} <> +rest:
      accts_credit_step(Nat.is_eq(ea, a), ea, eb, eh, amt, bump_h, rest, accts_credit_go(rest, a, amt, bump_h))

def ledger_fund(l: Ledger, a: Nat, amt: Nat) -> Ledger:
  match l:
    case Led{accts, sends, nid}:
      Led{accts_credit_go(accts, a, amt, False{}), sends, nid}

def sum_balances(xs: List<&2, Acct>) -> Nat:
  match xs:
    case Nil{}:
      0n
    case AcctRec{_, eb, _} <> rest:
      Nat.add(eb, sum_balances(rest))

def send_unreceived_val(rcvd: Bool, amt: Nat) -> Nat:
  match rcvd:
    case True{}:
      0n
    case False{}:
      amt

def sum_unreceived(xs: List<&2, SendRec>) -> Nat:
  match xs:
    case Nil{}:
      0n
    case SRec{_, _, _, amt, _, rcvd} <> rest:
      Nat.add(send_unreceived_val(rcvd, amt), sum_unreceived(rest))

def ledger_total_value(l: Ledger) -> Nat:
  match l:
    case Led{accts, sends, _}:
      Nat.add(sum_balances(accts), sum_unreceived(sends))

# Send lookup & first-match confirmation/receive mutations
def pick_maybe_send(hit: Bool, s: SendRec, fallback: Maybe<&2, SendRec>) -> Maybe<&2, SendRec>:
  match hit:
    case True{}:
      Some{s}
    case False{}:
      fallback

def sends_find(xs: List<&2, SendRec>, +sid: Nat) -> Maybe<&2, SendRec>:
  match xs:
    case Nil{}:
      None{}
    case SRec{+eid, fr, to, amt, conf, rcvd} <> rest:
      pick_maybe_send(Nat.is_eq(eid, sid), SRec{eid, fr, to, amt, conf, rcvd}, sends_find(rest, sid))

def find_send(l: Ledger, sid: Nat) -> Maybe<&2, SendRec>:
  match l:
    case Led{_, sends, _}:
      sends_find(sends, sid)

def sends_confirm_step(
  hit: Bool,
  eid: Nat,
  fr: Nat,
  to: Nat,
  amt: Nat,
  conf: Bool,
  rcvd: Bool,
  rest: List<&2, SendRec>,
  rec: List<&2, SendRec>
) -> List<&2, SendRec>:
  match hit:
    case True{}:
      SRec{eid, fr, to, amt, True{}, rcvd} <> rest
    case False{}:
      SRec{eid, fr, to, amt, conf, rcvd} <> rec

def sends_confirm_one(xs: List<&2, SendRec>, +sid: Nat) -> List<&2, SendRec>:
  match xs:
    case Nil{}:
      Nil{}
    case SRec{+eid, +fr, +to, +amt, +conf, +rcvd} <> +rest:
      sends_confirm_step(Nat.is_eq(eid, sid), eid, fr, to, amt, conf, rcvd, rest, sends_confirm_one(rest, sid))

def sends_confirm_many(ids: List<&2, Nat>, sends: List<&2, SendRec>) -> List<&2, SendRec>:
  match ids:
    case Nil{}:
      sends
    case sid <> rest:
      sends_confirm_many(rest, sends_confirm_one(sends, sid))

# Mutation hook #7 (receive-allows-double-spend)
def recv_mark_done() -> Bool:
  True{}

def sends_mark_received_step(
  hit: Bool,
  eid: Nat,
  fr: Nat,
  to: Nat,
  amt: Nat,
  conf: Bool,
  rcvd: Bool,
  rest: List<&2, SendRec>,
  rec: List<&2, SendRec>
) -> List<&2, SendRec>:
  match hit:
    case True{}:
      SRec{eid, fr, to, amt, conf, recv_mark_done()} <> rest
    case False{}:
      SRec{eid, fr, to, amt, conf, rcvd} <> rec

def sends_mark_received(xs: List<&2, SendRec>, +sid: Nat) -> List<&2, SendRec>:
  match xs:
    case Nil{}:
      Nil{}
    case SRec{+eid, +fr, +to, +amt, +conf, +rcvd} <> +rest:
      sends_mark_received_step(Nat.is_eq(eid, sid), eid, fr, to, amt, conf, rcvd, rest, sends_mark_received(rest, sid))

# =============================================================================
# 3. Dual-Ledger Transitions (Send, ConfirmMomentum, Receive)
# =============================================================================

# Mutation hook #1 (send-does-not-debit)
def send_debit_amount(amt: Nat) -> Nat:
  amt

# Mutation hook #2 (send-allows-overspend)
def send_balance_ok(bal: Nat, amt: Nat) -> Bool:
  Nat.is_le(amt, bal)

# Mutation hook #3 (send-skips-height-contig)
def send_height_ok(h: Nat, cur_h: Nat) -> Bool:
  Nat.is_eq(h, 1n+cur_h)

# Mutation hook #4 (send-auto-confirms)
def send_initial_confirmed() -> Bool:
  False{}

def ledger_send_bal(
  bal_ok: Bool,
  accts: List<&2, Acct>,
  sends: List<&2, SendRec>,
  +nid: Nat,
  +from: Nat,
  to: Nat,
  +amt: Nat
) -> LStepRes:
  match bal_ok:
    case False{}:
      LRes{LErrInsufficientBalance{}, Led{accts, sends, nid}}
    case True{}:
      accts1 = accts_debit_go(accts, from, send_debit_amount(amt), True{})
      s1 = {SRec{nid, from, to, amt, send_initial_confirmed(), False{}} : SendRec}
      LRes{LOk{}, Led{accts1, s1 <> sends, 1n+nid}}

def ledger_send_ht(
  ht_ok: Bool,
  +accts: List<&2, Acct>,
  sends: List<&2, SendRec>,
  nid: Nat,
  +from: Nat,
  to: Nat,
  +amt: Nat
) -> LStepRes:
  match ht_ok:
    case False{}:
      LRes{LErrHeightContig{}, Led{accts, sends, nid}}
    case True{}:
      ledger_send_bal(send_balance_ok(accts_get_bal(accts, from), amt), accts, sends, nid, from, to, amt)

def ledger_send(l: Ledger, +from: Nat, to: Nat, amt: Nat, h: Nat) -> LStepRes:
  match l:
    case Led{+accts, sends, nid}:
      ledger_send_ht(send_height_ok(h, accts_get_height(accts, from)), accts, sends, nid, from, to, amt)

# Mutation hook #11 (momentum-credits-balance)
def confirm_momentum_credit_bonus() -> Nat:
  0n

def apply_mom_bonus(bonus: Nat, accts: List<&2, Acct>) -> List<&2, Acct>:
  match bonus:
    case 0n:
      accts
    case 1n+bp:
      accts_credit_go(accts, 0n, 1n+bp, False{})

def confirm_momentum(l: Ledger, ids: List<&2, Nat>) -> Ledger:
  match l:
    case Led{accts, sends, nid}:
      Led{apply_mom_bonus(confirm_momentum_credit_bonus(), accts), sends_confirm_many(ids, sends), nid}

# Mainnet 10,109,240 Receiver Mismatch Height Gate (spec/05 §1.3)
# Mutation hook #9 (mainnet-gate-allows-non-mainnet-mismatch)
def allow_mismatch_chain_ok(chain_id: Nat) -> Bool:
  Nat.is_eq(chain_id, 1n)

# Mutation hook #10 (mainnet-gate-uses-le-instead-of-lt)
def allow_mismatch_height_ok(frontier_h: Nat, gate_h: Nat) -> Bool:
  Nat.is_lt(frontier_h, gate_h)

def allow_receiver_mismatch(chain_id: Nat, frontier_h: Nat, gate_h: Nat) -> Bool:
  Bool.and(allow_mismatch_chain_ok(chain_id), allow_mismatch_height_ok(frontier_h, gate_h))

def strict_addressee_enforced(chain_id: Nat, frontier_h: Nat, gate_h: Nat) -> Bool:
  Bool.not(allow_receiver_mismatch(chain_id, frontier_h, gate_h))

# Mutation hook #5 (receive-skips-height-contig)
def recv_height_ok(h: Nat, cur_h: Nat) -> Bool:
  Nat.is_eq(h, 1n+cur_h)

# Mutation hook #6 (receive-allows-unconfirmed)
def recv_check_confirmed(conf: Bool) -> Bool:
  conf

# Mutation hook #8 (receive-ignores-strict-addressee)
def recv_addressee_ok(strict: Bool, recv: Nat, to: Nat) -> Bool:
  Bool.or(Bool.not(strict), Nat.is_eq(recv, to))

def ledger_recv_already(
  already: Bool,
  accts: List<&2, Acct>,
  sends: List<&2, SendRec>,
  nid: Nat,
  recv: Nat,
  sid: Nat,
  amt: Nat
) -> LStepRes:
  match already:
    case True{}:
      LRes{LErrAlreadyReceived{}, Led{accts, sends, nid}}
    case False{}:
      accts1 = accts_credit_go(accts, recv, amt, True{})
      sends1 = sends_mark_received(sends, sid)
      LRes{LOk{}, Led{accts1, sends1, nid}}

def ledger_recv_addr(
  addr_ok: Bool,
  accts: List<&2, Acct>,
  sends: List<&2, SendRec>,
  nid: Nat,
  recv: Nat,
  sid: Nat,
  amt: Nat,
  rcvd: Bool
) -> LStepRes:
  match addr_ok:
    case False{}:
      LRes{LErrReceiverMismatch{}, Led{accts, sends, nid}}
    case True{}:
      ledger_recv_already(rcvd, accts, sends, nid, recv, sid, amt)

def ledger_recv_conf(
  conf_ok: Bool,
  accts: List<&2, Acct>,
  sends: List<&2, SendRec>,
  nid: Nat,
  +recv: Nat,
  sid: Nat,
  to: Nat,
  amt: Nat,
  rcvd: Bool,
  strict: Bool
) -> LStepRes:
  match conf_ok:
    case False{}:
      LRes{LErrUnconfirmed{}, Led{accts, sends, nid}}
    case True{}:
      ledger_recv_addr(recv_addressee_ok(strict, recv, to), accts, sends, nid, recv, sid, amt, rcvd)

def ledger_recv_found(
  ms: Maybe<&2, SendRec>,
  accts: List<&2, Acct>,
  sends: List<&2, SendRec>,
  nid: Nat,
  recv: Nat,
  sid: Nat,
  strict: Bool
) -> LStepRes:
  match ms:
    case None{}:
      LRes{LErrFromMissing{}, Led{accts, sends, nid}}
    case Some{SRec{_, _, to, amt, conf, rcvd}}:
      ledger_recv_conf(recv_check_confirmed(conf), accts, sends, nid, recv, sid, to, amt, rcvd, strict)

def ledger_recv_ht(
  ht_ok: Bool,
  accts: List<&2, Acct>,
  +sends: List<&2, SendRec>,
  nid: Nat,
  recv: Nat,
  +sid: Nat,
  strict: Bool
) -> LStepRes:
  match ht_ok:
    case False{}:
      LRes{LErrHeightContig{}, Led{accts, sends, nid}}
    case True{}:
      ledger_recv_found(sends_find(sends, sid), accts, sends, nid, recv, sid, strict)

def ledger_receive(l: Ledger, +recv: Nat, sid: Nat, h: Nat, strict: Bool) -> LStepRes:
  match l:
    case Led{+accts, sends, nid}:
      ledger_recv_ht(recv_height_ok(h, accts_get_height(accts, recv)), accts, sends, nid, recv, sid, strict)

def ledger_sends(l: Ledger) -> List<&2, SendRec>:
  match l:
    case Led{_, sends, _}:
      sends

def maybe_send_amount(ms: Maybe<&2, SendRec>) -> Nat:
  match ms:
    case None{}:
      0n
    case Some{SRec{_, _, _, amt, _, _}}:
      amt

def maybe_send_admissible(ms: Maybe<&2, SendRec>, recv: Nat, strict: Bool) -> Bool:
  match ms:
    case None{}:
      False{}
    case Some{SRec{_, _, to, _, conf, rcvd}}:
      Bool.and(conf, Bool.and(Bool.not(rcvd), Bool.or(Bool.not(strict), Nat.is_eq(recv, to))))

def recv_admitted_spec(l: Ledger, +recv: Nat, sid: Nat, h: Nat, strict: Bool) -> Bool:
  match l:
    case Led{accts, sends, _}:
      Bool.and(
        Nat.is_eq(h, 1n+accts_get_height(accts, recv)),
        maybe_send_admissible(sends_find(sends, sid), recv, strict))

# =============================================================================
# 4. EmbeddedRefundSpork Deposit & Rollback Refund (spec/05 §4 Steps 2-5)
# =============================================================================

type EmbOutcome is Data:
  EmbDeposited{amount: Nat}
  EmbMethodOk{amount: Nat}
  EmbRefundUser{amount: Nat}
  EmbRefundContract{amount: Nat}
  EmbRollbackNoRefund{}
  EmbStalled{}

def emb_outcome_eq(a: EmbOutcome, b: EmbOutcome) -> Bool:
  match a b:
    case EmbDeposited{x} EmbDeposited{y}:
      Nat.is_eq(x, y)
    case EmbMethodOk{x} EmbMethodOk{y}:
      Nat.is_eq(x, y)
    case EmbRefundUser{x} EmbRefundUser{y}:
      Nat.is_eq(x, y)
    case EmbRefundContract{x} EmbRefundContract{y}:
      Nat.is_eq(x, y)
    case EmbRollbackNoRefund{} EmbRollbackNoRefund{}:
      True{}
    case EmbStalled{} EmbStalled{}:
      True{}
    case _ _:
      False{}

# Mutation hook #12 (embedded-refund-spork-ignores-deposit)
def emb_empty_deposit_enabled(refund_spork: Bool) -> Bool:
  refund_spork

# Mutation hook #13 (rollback-stalls-post-spork-contract)
def rollback_contract_transfer_enabled(refund_spork: Bool) -> Bool:
  refund_spork

def rollback_embedded_contract(transfer_ok: Bool, amt: Nat) -> EmbOutcome:
  match transfer_ok:
    case True{}:
      EmbRefundContract{amt}
    case False{}:
      EmbStalled{}

def rollback_embedded_pos(refund_spork: Bool, sender_is_emb: Bool, amt: Nat) -> EmbOutcome:
  match sender_is_emb:
    case False{}:
      EmbRefundUser{amt}
    case True{}:
      rollback_embedded_contract(rollback_contract_transfer_enabled(refund_spork), amt)

def rollback_embedded(refund_spork: Bool, sender_is_emb: Bool, amt: Nat) -> EmbOutcome:
  match amt:
    case 0n:
      EmbRollbackNoRefund{}
    case 1n+ap:
      rollback_embedded_pos(refund_spork, sender_is_emb, 1n+ap)

def emb_recv_after_deposit(
  is_deposit: Bool,
  refund_spork: Bool,
  sender_is_emb: Bool,
  data_empty: Bool,
  method_ok: Bool,
  amt: Nat
) -> EmbOutcome:
  match is_deposit data_empty method_ok:
    case True{} _ _:
      EmbDeposited{amt}
    case False{} True{} _:
      # Empty data without deposit hits ErrContractMethodNotFound -> rollbackEmbedded
      rollback_embedded(refund_spork, sender_is_emb, amt)
    case False{} False{} True{}:
      EmbMethodOk{amt}
    case False{} False{} False{}:
      rollback_embedded(refund_spork, sender_is_emb, amt)

def embedded_receive_outcome(
  +refund_spork: Bool,
  +sender_is_emb: Bool,
  +data_empty: Bool,
  method_ok: Bool,
  amt: Nat
) -> EmbOutcome:
  is_dep = Bool.and(emb_empty_deposit_enabled(refund_spork), Bool.and(sender_is_emb, data_empty))
  emb_recv_after_deposit(is_dep, refund_spork, sender_is_emb, data_empty, method_ok, amt)

# =============================================================================
# 4B. Embedded Receive Ledger Transition & Unified LedgerStep Application
# =============================================================================

def emb_refund_amount(+a: Nat) -> Nat:
  a

# Descendant-inclusive account-chain height advance for embedded ContractReceive
# (internal/vm/supervisor/vm.go:808-837, :858-902):
#   - EmbDeposited / EmbMethodOk / EmbRollbackNoRefund: 0 descendants -> parent height cur_h + 1
#   - EmbRefundUser / EmbRefundContract: 1 refund ContractSend (cur_h + 1) + parent ContractReceive (cur_h + 2)
#   - EmbStalled: fatal error, no block committed -> height unchanged (delta 0)
def emb_outcome_height_delta(out: EmbOutcome) -> Nat:
  match out:
    case EmbDeposited{_}:
      1n
    case EmbMethodOk{_}:
      1n
    case EmbRefundUser{_}:
      2n
    case EmbRefundContract{_}:
      2n
    case EmbRollbackNoRefund{}:
      1n
    case EmbStalled{}:
      0n

def emb_parent_height_ok(h: Nat, cur_h: Nat, delta: Nat) -> Bool:
  Nat.is_eq(h, Nat.add(delta, cur_h))

# Two sequential account-chain blocks for refunding ContractReceive:
# height cur_h + 1 for the refund ContractSend descendant, height cur_h + 2 for the parent ContractReceive.
def accts_advance_refund_height(accts: List<&2, Acct>, +recv: Nat) -> List<&2, Acct>:
  accts_credit_go(accts_credit_go(accts, recv, 0n, True{}), recv, 0n, True{})

def ledger_emb_apply_outcome(
  out: EmbOutcome,
  accts: List<&2, Acct>,
  sends: List<&2, SendRec>,
  +nid: Nat,
  +recv: Nat,
  fr: Nat,
  sid: Nat
) -> Ledger:
  match out:
    case EmbDeposited{a}:
      Led{accts_credit_go(accts, recv, a, True{}), sends_mark_received(sends, sid), nid}
    case EmbMethodOk{a}:
      Led{accts_credit_go(accts, recv, a, True{}), sends_mark_received(sends, sid), nid}
    case EmbRefundUser{a}:
      Led{
        accts_advance_refund_height(accts, recv),
        SRec{nid, recv, fr, emb_refund_amount(a), False{}, False{}} <> sends_mark_received(sends, sid),
        1n+nid}
    case EmbRefundContract{a}:
      Led{
        accts_advance_refund_height(accts, recv),
        SRec{nid, recv, fr, emb_refund_amount(a), False{}, False{}} <> sends_mark_received(sends, sid),
        1n+nid}
    case EmbRollbackNoRefund{}:
      accts1 = accts_credit_go(accts, recv, 0n, True{})
      sends1 = sends_mark_received(sends, sid)
      Led{accts1, sends1, nid}
    case EmbStalled{}:
      Led{accts, sends, nid}

def ledger_emb_apply_ht(
  ht_ok: Bool,
  out: EmbOutcome,
  accts: List<&2, Acct>,
  sends: List<&2, SendRec>,
  nid: Nat,
  recv: Nat,
  fr: Nat,
  sid: Nat
) -> Ledger:
  match ht_ok:
    case False{}:
      Led{accts, sends, nid}
    case True{}:
      ledger_emb_apply_outcome(out, accts, sends, nid, recv, fr, sid)

def ledger_emb_recv_already(
  already: Bool,
  +accts: List<&2, Acct>,
  sends: List<&2, SendRec>,
  nid: Nat,
  +recv: Nat,
  fr: Nat,
  sid: Nat,
  h: Nat,
  amt: Nat,
  refund_spork: Bool,
  sender_is_emb: Bool,
  data_empty: Bool,
  method_ok: Bool
) -> Ledger:
  match already:
    case True{}:
      Led{accts, sends, nid}
    case False{}:
      +out = embedded_receive_outcome(refund_spork, sender_is_emb, data_empty, method_ok, amt)
      ht_ok = emb_parent_height_ok(h, accts_get_height(accts, recv), emb_outcome_height_delta(out))
      ledger_emb_apply_ht(ht_ok, out, accts, sends, nid, recv, fr, sid)

def ledger_emb_recv_addr(
  addr_ok: Bool,
  accts: List<&2, Acct>,
  sends: List<&2, SendRec>,
  nid: Nat,
  recv: Nat,
  fr: Nat,
  sid: Nat,
  h: Nat,
  amt: Nat,
  rcvd: Bool,
  refund_spork: Bool,
  sender_is_emb: Bool,
  data_empty: Bool,
  method_ok: Bool
) -> Ledger:
  match addr_ok:
    case False{}:
      Led{accts, sends, nid}
    case True{}:
      ledger_emb_recv_already(rcvd, accts, sends, nid, recv, fr, sid, h, amt, refund_spork, sender_is_emb, data_empty, method_ok)

def ledger_emb_recv_conf(
  conf_ok: Bool,
  accts: List<&2, Acct>,
  sends: List<&2, SendRec>,
  nid: Nat,
  +recv: Nat,
  fr: Nat,
  sid: Nat,
  h: Nat,
  to: Nat,
  amt: Nat,
  rcvd: Bool,
  strict: Bool,
  refund_spork: Bool,
  sender_is_emb: Bool,
  data_empty: Bool,
  method_ok: Bool
) -> Ledger:
  match conf_ok:
    case False{}:
      Led{accts, sends, nid}
    case True{}:
      ledger_emb_recv_addr(recv_addressee_ok(strict, recv, to), accts, sends, nid, recv, fr, sid, h, amt, rcvd, refund_spork, sender_is_emb, data_empty, method_ok)

def ledger_emb_recv_found(
  ms: Maybe<&2, SendRec>,
  accts: List<&2, Acct>,
  sends: List<&2, SendRec>,
  nid: Nat,
  recv: Nat,
  sid: Nat,
  h: Nat,
  strict: Bool,
  refund_spork: Bool,
  sender_is_emb: Bool,
  data_empty: Bool,
  method_ok: Bool
) -> Ledger:
  match ms:
    case None{}:
      Led{accts, sends, nid}
    case Some{SRec{_, fr, to, amt, conf, rcvd}}:
      ledger_emb_recv_conf(recv_check_confirmed(conf), accts, sends, nid, recv, fr, sid, h, to, amt, rcvd, strict, refund_spork, sender_is_emb, data_empty, method_ok)

def ledger_emb_receive(
  l: Ledger,
  recv: Nat,
  +sid: Nat,
  h: Nat,
  strict: Bool,
  refund_spork: Bool,
  sender_is_emb: Bool,
  data_empty: Bool,
  method_ok: Bool
) -> Ledger:
  match l:
    case Led{accts, +sends, nid}:
      ledger_emb_recv_found(
        sends_find(sends, sid),
        accts, sends, nid, recv, sid, h, strict,
        refund_spork, sender_is_emb, data_empty, method_ok)

def apply_step(step: LedgerStep, l: Ledger) -> Ledger:
  match step:
    case StepSend{fr, to, amt, h}:
      lsr_ledger(ledger_send(l, fr, to, amt, h))
    case StepConfirm{ids}:
      confirm_momentum(l, ids)
    case StepReceive{recv, sid, h, strict}:
      lsr_ledger(ledger_receive(l, recv, sid, h, strict))
    case StepEmbReceive{recv, sid, h, strict, rsp, semb, demp, mok}:
      ledger_emb_receive(l, recv, sid, h, strict, rsp, semb, demp, mok)

def apply_steps(steps: List<&2, LedgerStep>, l: Ledger) -> Ledger:
  match steps:
    case Nil{}:
      l
    case st <> rest:
      apply_steps(rest, apply_step(st, l))

# =============================================================================
# 5. Token.Burn() Recovery Height Binary Search (spec/05 §3.1 #7)
# =============================================================================

type SporkSchedule is Data:
  SporkSched{activated: Bool, enf_height: Nat}

# Mutation hook #15 (spork-active-at-height-one)
def spork_height_above_one(h: Nat) -> Bool:
  Nat.is_gt(h, 1n)

def spork_active_at(sp: SporkSchedule, +h: Nat) -> Bool:
  match sp:
    case SporkSched{False{}, _}:
      False{}
    case SporkSched{True{}, enf_h}:
      Bool.and(spork_height_above_one(h), Nat.is_le(enf_h, h))

# Mutation hook #14 (bsearch-skips-mid-on-left)
def bsearch_left_hi(mid: Nat) -> Nat:
  mid

def bsearch_choose_active(
  mid_active: Bool,
  lo: Nat,
  +mid: Nat,
  hi: Nat,
  rec: Nat -> Nat -> Nat
) -> Nat:
  match mid_active:
    case True{}:
      rec(lo, bsearch_left_hi(mid))
    case False{}:
      rec(1n+mid, hi)

def bsearch_choose(
  eq: Bool,
  mid_active: Bool,
  +lo: Nat,
  mid: Nat,
  hi: Nat,
  rec: Nat -> Nat -> Nat
) -> Nat:
  match eq:
    case True{}:
      lo
    case False{}:
      bsearch_choose_active(mid_active, lo, mid, hi, rec)

def bsearch_go(fuel: Nat, +sp: SporkSchedule, +lo: Nat, +hi: Nat) -> Nat:
  match fuel:
    case 0n:
      lo
    case 1n+fp:
      +mid = Nat.add(lo, Nat.div(Nat.sub(hi, lo), 2n))
      bsearch_choose(
        Nat.is_eq(lo, hi),
        spork_active_at(sp, mid),
        lo, mid, hi,
        lo2 => hi2 => bsearch_go(fp, sp, lo2, hi2))

def recovery_bsearch_dispatch(valid: Bool, sp: SporkSchedule, +lo: Nat, +hi: Nat) -> Maybe<&2, Nat>:
  match valid:
    case False{}:
      None{}
    case True{}:
      Some{bsearch_go(Nat.sub(hi, lo), sp, lo, hi)}

def recovery_height_bsearch(+sp: SporkSchedule, +lo: Nat, +hi: Nat) -> Maybe<&2, Nat>:
  valid = Bool.and(Nat.is_le(lo, hi), spork_active_at(sp, hi))
  recovery_bsearch_dispatch(valid, sp, lo, hi)

# Mutation hook #16 (burn-recovery-allows-non-burn)
def burn_recovery_selector_ok(is_token_burn: Bool) -> Bool:
  is_token_burn

def contract_receive_ma_recovery(
  eligible: Bool,
  sp: SporkSchedule,
  send_conf_h: Nat,
  frontier_h: Nat,
  ma_h: Nat
) -> Bool:
  match eligible:
    case False{}:
      False{}
    case True{}:
      maybe_nat_eq(recovery_height_bsearch(sp, send_conf_h, frontier_h), Some{ma_h})

def contract_receive_ma_dispatch(
  exact_match: Bool,
  +sp: SporkSchedule,
  is_emb_sender: Bool,
  is_token_burn: Bool,
  +send_conf_h: Nat,
  frontier_h: Nat,
  ma_h: Nat
) -> Bool:
  match exact_match:
    case True{}:
      True{}
    case False{}:
      pre_spork = Bool.not(spork_active_at(sp, send_conf_h))
      elig = Bool.and(is_emb_sender, Bool.and(burn_recovery_selector_ok(is_token_burn), pre_spork))
      contract_receive_ma_recovery(elig, sp, send_conf_h, frontier_h, ma_h)

def contract_receive_ma_valid(
  sp: SporkSchedule,
  is_emb_sender: Bool,
  is_token_burn: Bool,
  +send_conf_h: Nat,
  frontier_h: Nat,
  +ma_h: Nat
) -> Bool:
  contract_receive_ma_dispatch(
    Nat.is_eq(ma_h, send_conf_h),
    sp, is_emb_sender, is_token_burn, send_conf_h, frontier_h, ma_h)

# =============================================================================
# 6. End-to-End Phase 4A (`ledger`) Concrete Verification Story
# =============================================================================

def story_ledger_pipeline() -> Bool:
  # 1. Dual-ledger fund, send, overspend reject, height contiguity, confirm, receive, double-receive reject
  +l0 = ledger_fund(empty_ledger(), 1n, 100n)
  +r_over = ledger_send(l0, 1n, 2n, 150n, 1n)
  +r_gap = ledger_send(l0, 1n, 2n, 40n, 2n)
  +r_send = ledger_send(l0, 1n, 2n, 40n, 1n)
  +l1 = lsr_ledger(r_send)
  +r_unconf = ledger_receive(l1, 2n, 0n, 1n, True{})
  +l2 = confirm_momentum(l1, [0n])
  +r_wrong = ledger_receive(l2, 3n, 0n, 1n, True{})
  +r_ok = ledger_receive(l2, 2n, 0n, 1n, True{})
  +l3 = lsr_ledger(r_ok)
  +r_dup = ledger_receive(l3, 2n, 0n, 2n, True{})
  dl_ok = Bool.and(
    ledger_status_eq(lsr_status(r_over), LErrInsufficientBalance{}),
    Bool.and(
      ledger_status_eq(lsr_status(r_gap), LErrHeightContig{}),
      Bool.and(
        ledger_status_eq(lsr_status(r_unconf), LErrUnconfirmed{}),
        Bool.and(
          ledger_status_eq(lsr_status(r_wrong), LErrReceiverMismatch{}),
          Bool.and(
            ledger_status_eq(lsr_status(r_ok), LOk{}),
            Bool.and(
              ledger_status_eq(lsr_status(r_dup), LErrAlreadyReceived{}),
              Bool.and(
                Nat.is_eq(ledger_total_value(l3), 100n),
                Bool.and(Nat.is_eq(acct_balance(l3, 1n), 60n), Nat.is_eq(acct_balance(l3, 2n), 40n)))))))))
  # 2. Mainnet 10,109,240 gate (parameterized with gate_h = 10n)
  gate_ok = Bool.and(
    Bool.not(strict_addressee_enforced(1n, 9n, 10n)),
    Bool.and(
      strict_addressee_enforced(1n, 10n, 10n),
      strict_addressee_enforced(2n, 5n, 10n)))
  # 3. EmbeddedRefundSpork deposit vs pre-spork stall & rollback
  emb_ok = Bool.and(
    emb_outcome_eq(embedded_receive_outcome(True{}, True{}, True{}, False{}, 25n), EmbDeposited{25n}),
    Bool.and(
      emb_outcome_eq(embedded_receive_outcome(False{}, True{}, True{}, False{}, 25n), EmbStalled{}),
      Bool.and(
        emb_outcome_eq(embedded_receive_outcome(True{}, True{}, False{}, False{}, 25n), EmbRefundContract{25n}),
        emb_outcome_eq(embedded_receive_outcome(False{}, False{}, False{}, False{}, 25n), EmbRefundUser{25n}))))
  # 4. Token.Burn() recovery height binary search
  +sp = {SporkSched{True{}, 12n} : SporkSchedule}
  rec_ok = Bool.and(
    maybe_nat_eq(recovery_height_bsearch(sp, 5n, 20n), Some{12n}),
    Bool.and(
      contract_receive_ma_valid(sp, True{}, True{}, 5n, 20n, 12n),
      Bool.not(contract_receive_ma_valid(sp, True{}, False{}, 5n, 20n, 12n))))
  Bool.and(dl_ok, Bool.and(gate_ok, Bool.and(emb_ok, rec_ok)))

# =============================================================================
# 7. Hardening-Off Legacy Equivalence (v0.0.10 Compatibility Across 7 Spork Rules)
# =============================================================================

type HardeningRule is Data:
  RuleEmbeddedRefund{is_emb_sender: Bool, data_empty: Bool, method_ok: Bool, amt: Nat}
  RulePowTarget{half_w: Nat, d: Nat, v: Nat}
  RuleRecency{is_emb: Bool, canon_ok: Bool, stale: Bool}
  RuleHtlcSendLen{plen: Nat}
  RuleStakeCancelRepeat{now: Nat}
  RuleEpochTerms{settled_terms: Nat, live_terms: Nat}
  RuleBridgeRedeemPair{zts_match: Bool, addr_match: Bool, redeemable: Bool}

type RuleOutcome is Data:
  ROEmb{out: EmbOutcome}
  ROBool{ok: Bool}
  RONat{val: Nat}
  ROStakeOverwrite{revoke_time: Nat}
  ROStakeErrAlreadyRevoked{}
  ROBridgeUnavailable{}
  ROBridgeRedeem{ok: Bool}

def rule_outcome_eq(a: RuleOutcome, b: RuleOutcome) -> Bool:
  match a b:
    case ROEmb{x} ROEmb{y}:
      emb_outcome_eq(x, y)
    case ROBool{x} ROBool{y}:
      bool_eq(x, y)
    case RONat{x} RONat{y}:
      Nat.is_eq(x, y)
    case ROStakeOverwrite{x} ROStakeOverwrite{y}:
      Nat.is_eq(x, y)
    case ROStakeErrAlreadyRevoked{} ROStakeErrAlreadyRevoked{}:
      True{}
    case ROBridgeUnavailable{} ROBridgeUnavailable{}:
      True{}
    case ROBridgeRedeem{x} ROBridgeRedeem{y}:
      bool_eq(x, y)
    case _ _:
      False{}

# PoW target helpers (PR #346 signed legacy wrap vs post-DP unsigned target)
def h_pow_target_unsigned(+mod_w: Nat, d: Nat) -> Nat:
  match d:
    case 0n:
      0n
    case 1n+0n:
      0n
    case 1n+1n+dp:
      Nat.sub(mod_w, Nat.div(mod_w, 2n+dp))

def h_pow_legacy_neg(mod_w: Nat, m: Nat) -> Nat:
  match m:
    case 0n:
      0n
    case 1n+0n:
      0n
    case 1n+1n+mp:
      Nat.div(mod_w, 2n+mp)

def h_pow_legacy_dispatch(is_low: Bool, +mod_w: Nat, +d: Nat) -> Nat:
  match is_low:
    case True{}:
      h_pow_target_unsigned(mod_w, d)
    case False{}:
      h_pow_legacy_neg(mod_w, Nat.sub(mod_w, d))

def h_pow_target_legacy(+half_w: Nat, +d: Nat) -> Nat:
  mod_w = Nat.add(half_w, half_w)
  h_pow_legacy_dispatch(Nat.is_lt(d, half_w), mod_w, d)

def h_pow_select(spork_on: Bool, +half_w: Nat, d: Nat) -> Nat:
  match spork_on:
    case False{}:
      h_pow_target_legacy(half_w, d)
    case True{}:
      h_pow_target_unsigned(Nat.add(half_w, half_w), d)

def h_pow_check(spork_on: Bool, half_w: Nat, d: Nat, v: Nat) -> Bool:
  match d:
    case 0n:
      True{}
    case 1n+dp:
      Nat.is_le(h_pow_select(spork_on, half_w, 1n+dp), v)

# Independent frozen v0.0.10 PoW target & check (never delegates to gated h_pow_* helpers)
def legacy_v0010_pow_pos(+mod_w: Nat, d: Nat) -> Nat:
  match d:
    case 0n:
      0n
    case 1n+0n:
      0n
    case 1n+1n+dp:
      Nat.sub(mod_w, Nat.div(mod_w, 2n+dp))

def legacy_v0010_pow_neg(mod_w: Nat, m: Nat) -> Nat:
  match m:
    case 0n:
      0n
    case 1n+0n:
      0n
    case 1n+1n+mp:
      Nat.div(mod_w, 2n+mp)

def legacy_v0010_pow_target_branch(is_low: Bool, +mod_w: Nat, +d: Nat) -> Nat:
  match is_low:
    case True{}:
      legacy_v0010_pow_pos(mod_w, d)
    case False{}:
      legacy_v0010_pow_neg(mod_w, Nat.sub(mod_w, d))

def legacy_v0010_pow_target(+half_w: Nat, +d: Nat) -> Nat:
  mod_w = Nat.add(half_w, half_w)
  legacy_v0010_pow_target_branch(Nat.is_lt(d, half_w), mod_w, d)

def legacy_v0010_pow_check(half_w: Nat, d: Nat, v: Nat) -> Bool:
  match d:
    case 0n:
      True{}
    case 1n+dp:
      Nat.is_le(legacy_v0010_pow_target(half_w, 1n+dp), v)

# Independent frozen v0.0.10 embedded receive model
def legacy_v0010_rollback(sender_is_emb: Bool, amt: Nat) -> EmbOutcome:
  match sender_is_emb amt:
    case _ 0n:
      EmbRollbackNoRefund{}
    case False{} 1n+ap:
      EmbRefundUser{1n+ap}
    case True{} 1n+ap:
      EmbStalled{}

def legacy_v0010_emb_recv(sender_is_emb: Bool, data_empty: Bool, method_ok: Bool, amt: Nat) -> EmbOutcome:
  match data_empty method_ok:
    case True{} _:
      legacy_v0010_rollback(sender_is_emb, amt)
    case False{} True{}:
      EmbMethodOk{amt}
    case False{} False{}:
      legacy_v0010_rollback(sender_is_emb, amt)

# Spork-gate hooks (clean mutant targets for hardening-leak checks)
def hardening_recency_gate(spork_on: Bool) -> Bool:
  spork_on

# BridgeAndLiquiditySpork method availability gate (internal/vm/supervisor/registry_all.go:49-51)
def hardening_bridge_gate(spork_on: Bool) -> Bool:
  spork_on

def h_recency_eval(enforced: Bool, is_emb: Bool, canon_ok: Bool, stale: Bool) -> Bool:
  match enforced is_emb:
    case False{} _:
      True{}
    case True{} True{}:
      True{}
    case True{} False{}:
      Bool.and(canon_ok, Bool.not(stale))

def h_htlc_len_eval(spork_on: Bool, plen: Nat) -> Bool:
  match spork_on:
    case False{}:
      True{}
    case True{}:
      Nat.is_le(plen, 255n)

def h_stake_repeat_eval(spork_on: Bool, now: Nat) -> RuleOutcome:
  match spork_on:
    case False{}:
      ROStakeOverwrite{now}
    case True{}:
      ROStakeErrAlreadyRevoked{}

def h_epoch_terms_eval(spork_on: Bool, settled_terms: Nat, live_terms: Nat) -> Nat:
  match spork_on:
    case False{}:
      live_terms
    case True{}:
      settled_terms

# Active Bridge.Redeem strict (TokenStandard, TokenAddress) + Redeemable validation
# (internal/vm/contracts/bridge/methods.go:541-559) — independent of method availability.
def h_bridge_redeem_pair_ok(zts_match: Bool, addr_match: Bool, redeemable: Bool) -> Bool:
  Bool.and(zts_match, Bool.and(addr_match, redeemable))

# Bridge.Redeem dispatch: unavailable pre-BridgeAndLiquiditySpork (ErrContractDoesntExist);
# when active, strictly validates pair + redeemable (no permissive partial-match path).
def h_bridge_redeem_eval(dispatched: Bool, zts_match: Bool, addr_match: Bool, redeemable: Bool) -> RuleOutcome:
  match dispatched:
    case False{}:
      ROBridgeUnavailable{}
    case True{}:
      ROBridgeRedeem{h_bridge_redeem_pair_ok(zts_match, addr_match, redeemable)}

# Spork-gated step across all 7 spork-gated rules on dev
def gated_step(spork_on: Bool, rule: HardeningRule) -> RuleOutcome:
  match rule:
    case RuleEmbeddedRefund{is_emb, data_empty, method_ok, amt}:
      ROEmb{embedded_receive_outcome(spork_on, is_emb, data_empty, method_ok, amt)}
    case RulePowTarget{half_w, d, v}:
      ROBool{h_pow_check(spork_on, half_w, d, v)}
    case RuleRecency{is_emb, canon_ok, stale}:
      ROBool{h_recency_eval(hardening_recency_gate(spork_on), is_emb, canon_ok, stale)}
    case RuleHtlcSendLen{plen}:
      ROBool{h_htlc_len_eval(spork_on, plen)}
    case RuleStakeCancelRepeat{now}:
      h_stake_repeat_eval(spork_on, now)
    case RuleEpochTerms{settled_terms, live_terms}:
      RONat{h_epoch_terms_eval(spork_on, settled_terms, live_terms)}
    case RuleBridgeRedeemPair{zts_match, addr_match, redeemable}:
      h_bridge_redeem_eval(hardening_bridge_gate(spork_on), zts_match, addr_match, redeemable)

# Independent frozen v0.0.10 legacy step across all 7 spork-gated rules
def frozen_legacy_v0010_step(rule: HardeningRule) -> RuleOutcome:
  match rule:
    case RuleEmbeddedRefund{is_emb, data_empty, method_ok, amt}:
      ROEmb{legacy_v0010_emb_recv(is_emb, data_empty, method_ok, amt)}
    case RulePowTarget{half_w, d, v}:
      ROBool{legacy_v0010_pow_check(half_w, d, v)}
    case RuleRecency{_, _, _}:
      ROBool{True{}}
    case RuleHtlcSendLen{_}:
      ROBool{True{}}
    case RuleStakeCancelRepeat{now}:
      ROStakeOverwrite{now}
    case RuleEpochTerms{_, live_terms}:
      RONat{live_terms}
    case RuleBridgeRedeemPair{_, _, _}:
      ROBridgeUnavailable{}

# =============================================================================
# 8. Composed Block Verifier Soundness (spec/05 §3.1)
# =============================================================================

type VerifierBlock is Data:
  VSend{
    signer: Nat,
    to: Nat,
    amount: Nat,
    height: Nat,
    is_emb: Bool,
    used_plasma: Nat,
    pow_val: Nat
  }
  VRecv{
    signer: Nat,
    send_id: Nat,
    height: Nat,
    strict: Bool,
    is_emb: Bool,
    used_plasma: Nat,
    pow_val: Nat
  }

type VerifyRes is Data:
  VAccept{next: Ledger}
  VReject{}

def vblk_signer(blk: VerifierBlock) -> Nat:
  match blk:
    case VSend{s, _, _, _, _, _, _}:
      s
    case VRecv{s, _, _, _, _, _, _}:
      s

def vblk_is_emb(blk: VerifierBlock) -> Bool:
  match blk:
    case VSend{_, _, _, _, e, _, _}:
      e
    case VRecv{_, _, _, _, e, _, _}:
      e

def vblk_plasma(blk: VerifierBlock) -> Nat:
  match blk:
    case VSend{_, _, _, _, _, p, _}:
      p
    case VRecv{_, _, _, _, _, p, _}:
      p

def vblk_pow_val(blk: VerifierBlock) -> Nat:
  match blk:
    case VSend{_, _, _, _, _, _, pv}:
      pv
    case VRecv{_, _, _, _, _, _, pv}:
      pv

def verify_res_accepted(r: VerifyRes) -> Bool:
  match r:
    case VAccept{_}:
      True{}
    case VReject{}:
      False{}

def verify_plasma_ok(used_plasma: Nat, plasma_cap: Nat) -> Bool:
  Nat.is_le(used_plasma, plasma_cap)

def verify_pow_cmp(pow_target: Nat, pow_val: Nat) -> Bool:
  Nat.is_le(pow_target, pow_val)

def verify_pow_ok(pow_req: Bool, pow_target: Nat, pow_val: Nat) -> Bool:
  match pow_req:
    case False{}:
      True{}
    case True{}:
      verify_pow_cmp(pow_target, pow_val)

# Step 7 (internal/vm/verifier/account_block.go:337-345): canonical MA is ALWAYS
# required regardless of DynamicPlasmaSpork or whether the block is embedded.
def verify_canon_ok(canon_ok: Bool) -> Bool:
  canon_ok

# Step 9 (internal/vm/verifier/account_block.go:451-470, internal/chain/recency.go:132-189):
# post-DP user acknowledgement recency check (exempts pre-DP and embedded blocks).
def verify_recency_user_ok(canon_ok: Bool, ma_recent: Bool) -> Bool:
  Bool.and(canon_ok, ma_recent)

def verify_recency_ok(dp_on: Bool, is_emb: Bool, canon_ok: Bool, ma_recent: Bool) -> Bool:
  match dp_on is_emb:
    case False{} _:
      True{}
    case True{} True{}:
      True{}
    case True{} False{}:
      verify_recency_user_ok(canon_ok, ma_recent)

def verify_ledger_step(l: Ledger, blk: VerifierBlock) -> LStepRes:
  match blk:
    case VSend{signer, to, amt, h, _, _, _}:
      ledger_send(l, signer, to, amt, h)
    case VRecv{signer, sid, h, strict, _, _, _}:
      ledger_receive(l, signer, sid, h, strict)

def verify_dispatch_ledger(res: LStepRes) -> VerifyRes:
  match res:
    case LRes{LOk{}, l_next}:
      VAccept{l_next}
    case LRes{_, _}:
      VReject{}

def verify_dispatch_checks(checks_ok: Bool, l: Ledger, blk: VerifierBlock) -> VerifyRes:
  match checks_ok:
    case False{}:
      VReject{}
    case True{}:
      verify_dispatch_ledger(verify_ledger_step(l, blk))

def verify_block(
  l: Ledger,
  +blk: VerifierBlock,
  plasma_cap: Nat,
  pow_req: Bool,
  pow_target: Nat,
  dp_on: Bool,
  +canon_ok: Bool,
  ma_recent: Bool
) -> VerifyRes:
  p_ok = verify_plasma_ok(vblk_plasma(blk), plasma_cap)
  w_ok = verify_pow_ok(pow_req, pow_target, vblk_pow_val(blk))
  c_ok = verify_canon_ok(canon_ok)
  r_ok = verify_recency_ok(dp_on, vblk_is_emb(blk), canon_ok, ma_recent)
  verify_dispatch_checks(Bool.and(p_ok, Bool.and(w_ok, Bool.and(c_ok, r_ok))), l, blk)

# =============================================================================
# 9. Token.Burn() Supply Underflow Guard (PR #359, internal/vm/contracts/token)
# =============================================================================

type TokenBurnStatus is Data:
  TBOk{}
  TBErrUnderflow{}

type TokenBurnRes is Data:
  TBRes{status: TokenBurnStatus, total_supply: Nat, max_supply: Nat}

def tb_status(r: TokenBurnRes) -> TokenBurnStatus:
  match r:
    case TBRes{st, _, _}:
      st

def tb_total_supply(r: TokenBurnRes) -> Nat:
  match r:
    case TBRes{_, ts, _}:
      ts

def tb_max_supply(r: TokenBurnRes) -> Nat:
  match r:
    case TBRes{_, _, ms}:
      ms

def token_burn_status_eq(a: TokenBurnStatus, b: TokenBurnStatus) -> Bool:
  match a b:
    case TBOk{} TBOk{}:
      True{}
    case TBErrUnderflow{} TBErrUnderflow{}:
      True{}
    case _ _:
      False{}

def token_burn_total_ok(total_supply: Nat, burn_amt: Nat) -> Bool:
  Nat.is_le(burn_amt, total_supply)

def token_burn_max_ok(max_supply: Nat, burn_amt: Nat) -> Bool:
  Nat.is_le(burn_amt, max_supply)

def token_burn_max_step(
  max_ok: Bool,
  total_supply: Nat,
  new_total: Nat,
  max_supply: Nat,
  burn_amt: Nat
) -> TokenBurnRes:
  match max_ok:
    case False{}:
      TBRes{TBErrUnderflow{}, total_supply, max_supply}
    case True{}:
      TBRes{TBOk{}, new_total, Nat.sub(max_supply, burn_amt)}

def token_burn_mintable_step(
  is_mintable: Bool,
  +total_supply: Nat,
  +max_supply: Nat,
  +burn_amt: Nat
) -> TokenBurnRes:
  match is_mintable:
    case True{}:
      TBRes{TBOk{}, Nat.sub(total_supply, burn_amt), max_supply}
    case False{}:
      token_burn_max_step(
        token_burn_max_ok(max_supply, burn_amt),
        total_supply,
        Nat.sub(total_supply, burn_amt),
        max_supply,
        burn_amt)

def token_burn_total_step(
  tot_ok: Bool,
  total_supply: Nat,
  max_supply: Nat,
  is_mintable: Bool,
  burn_amt: Nat
) -> TokenBurnRes:
  match tot_ok:
    case False{}:
      TBRes{TBErrUnderflow{}, total_supply, max_supply}
    case True{}:
      token_burn_mintable_step(is_mintable, total_supply, max_supply, burn_amt)

def token_burn(+total_supply: Nat, max_supply: Nat, is_mintable: Bool, +burn_amt: Nat) -> TokenBurnRes:
  token_burn_total_step(token_burn_total_ok(total_supply, burn_amt), total_supply, max_supply, is_mintable, burn_amt)
