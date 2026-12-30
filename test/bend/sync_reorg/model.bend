import Base
import ../common/arith.bend as Arith

# Phase 6 formal model (`sync_reorg`):
#  1. Stage-2 parallel pre-verification vs serial verification equivalence
#     (exact consensus error precedence, spec/02 §4.2).
#  2. 30-block strict `>` longest-chain reorg, FinalityWatermark clamping,
#     and atomic canonical + AccountPool rollback restoration (spec/08 §2.2).
#  3. Peer quarantine (origin_peer only) and session origin drop (spec/08 §2.2).
#  4. RequestBudget (8x miss penalty, refill, burst disconnect) and PeerDB
#     two-tier eviction (youngest newcomer < 24h before established, then
#     largest origin group oldest-seen), plus sqrt broadcast fanout (spec/08 §1.3, §2.2).
# Pure terminating Bend 2.0.40 (strict left-to-right structural termination).

# =============================================================================
# 0. Generic Helpers
# =============================================================================

def pick_bool(c: Bool, t: Bool, f: Bool) -> Bool:
  match c:
    case True{}:
      t
    case False{}:
      f

def pick_nat(c: Bool, t: Nat, f: Nat) -> Nat:
  match c:
    case True{}:
      t
    case False{}:
      f

def nat_min(+a: Nat, +b: Nat) -> Nat:
  pick_nat(Nat.is_le(a, b), a, b)

def nat_list_mem(xs: List<&2, Nat>, +target: Nat) -> Bool:
  match xs:
    case Nil{}:
      False{}
    case x <> rest:
      Bool.or(Nat.is_eq(x, target), nat_list_mem(rest, target))

def pick_nat_list(c: Bool, t: List<&2, Nat>, f: List<&2, Nat>) -> List<&2, Nat>:
  match c:
    case True{}:
      t
    case False{}:
      f

def nat_list_remove(xs: List<&2, Nat>, +target: Nat) -> List<&2, Nat>:
  match xs:
    case Nil{}:
      Nil{}
    case +x <> rest:
      +rest1 = nat_list_remove(rest, target)
      pick_nat_list(Nat.is_eq(x, target), rest1, x <> rest1)

def nat_list_drop(n: Nat, xs: List<&2, Nat>) -> List<&2, Nat>:
  match n xs:
    case 0n _:
      xs
    case 1n+_ Nil{}:
      Nil{}
    case 1n+np _ <> rest:
      nat_list_drop(np, rest)

# =============================================================================
# 1. Stage-2 Parallel Pre-Verification vs Serial Equivalence (spec/02 §4.2)
# =============================================================================
# Exact consensus check precedence per DetailedMomentum item:
#   1. context_ok (version, chainId, parent linkage — Stage-4 stateful)
#   2. hash_ok    (stateless ComputeHash == Hash — Stage-2 pre-verifiable)
#   3. sig_ok     (stateless Ed25519 / PR #350 pubkey len — Stage-2 pre-verifiable)
#   4. pow_ok     (stateless CheckPoWNonce — Stage-2 pre-verifiable)
#   5. state_ok   (VM execution & ChangesHash — Stage-4 stateful)

type MomItem is Data:
  MItem{context_ok: Bool, hash_ok: Bool, sig_ok: Bool, pow_ok: Bool, state_ok: Bool}

type PreverifiedItem is Data:
  PVItem{item: MomItem, pv_hash: Bool, pv_sig: Bool, pv_pow: Bool}

type VerifyErr is Data:
  VOk{}
  VErrContext{}
  VErrHash{}
  VErrSig{}
  VErrPoW{}
  VErrState{}

type VerifyRes is Data:
  VRes{idx: Nat, err: VerifyErr}

def vres_err(r: VerifyRes) -> VerifyErr:
  match r:
    case VRes{_, e}:
      e

def vres_idx(r: VerifyRes) -> Nat:
  match r:
    case VRes{i, _}:
      i

def verify_err_eq(a: VerifyErr, b: VerifyErr) -> Bool:
  match a b:
    case VOk{} VOk{}:
      True{}
    case VErrContext{} VErrContext{}:
      True{}
    case VErrHash{} VErrHash{}:
      True{}
    case VErrSig{} VErrSig{}:
      True{}
    case VErrPoW{} VErrPoW{}:
      True{}
    case VErrState{} VErrState{}:
      True{}
    case _ _:
      False{}

def verify_res_eq(a: VerifyRes, b: VerifyRes) -> Bool:
  match a b:
    case VRes{i1, e1} VRes{i2, e2}:
      Bool.and(Nat.is_eq(i1, i2), verify_err_eq(e1, e2))

def check_crypto_and_state(hash_ok: Bool, sig_ok: Bool, pow_ok: Bool, state_ok: Bool) -> VerifyErr:
  match hash_ok sig_ok pow_ok state_ok:
    case False{} _ _ _:
      VErrHash{}
    case True{} False{} _ _:
      VErrSig{}
    case True{} True{} False{} _:
      VErrPoW{}
    case True{} True{} True{} False{}:
      VErrState{}
    case True{} True{} True{} True{}:
      VOk{}

def verify_item_serial(m: MomItem) -> VerifyErr:
  match m:
    case MItem{ctx_ok, h_ok, s_ok, p_ok, st_ok}:
      match ctx_ok:
        case False{}:
          VErrContext{}
        case True{}:
          check_crypto_and_state(h_ok, s_ok, p_ok, st_ok)

def verify_batch_serial_step(e: VerifyErr, idx: Nat, cont: Nat -> VerifyRes) -> VerifyRes:
  match e:
    case VOk{}:
      cont(1n+idx)
    case other:
      VRes{idx, other}

def verify_batch_serial_go(xs: List<&2, MomItem>, +idx: Nat) -> VerifyRes:
  match xs:
    case Nil{}:
      VRes{idx, VOk{}}
    case m <> rest:
      verify_batch_serial_step(verify_item_serial(m), idx, next_i => verify_batch_serial_go(rest, next_i))

def verify_batch_serial(xs: List<&2, MomItem>) -> VerifyRes:
  verify_batch_serial_go(xs, 0n)

# Stage 2: Stateless parallel pre-verifier attaches verdicts without aborting out-of-order.
def stage2_preverify_item(m: MomItem) -> PreverifiedItem:
  match m:
    case MItem{ctx_ok, +h_ok, +s_ok, +p_ok, st_ok}:
      PVItem{MItem{ctx_ok, h_ok, s_ok, p_ok, st_ok}, h_ok, s_ok, p_ok}

def stage2_preverify_batch(xs: List<&2, MomItem>) -> List<&2, PreverifiedItem>:
  match xs:
    case Nil{}:
      Nil{}
    case m <> rest:
      stage2_preverify_item(m) <> stage2_preverify_batch(rest)

# Mutant hooks for Stage 4 error precedence and PoW verdict consultation.
def stage4_check_context_first() -> Bool:
  True{}

def stage4_consult_pow(ok: Bool) -> Bool:
  ok

def stage4_crypto_before_ctx(h_ok: Bool, s_ok: Bool, p_ok: Bool, ctx_ok: Bool, st_ok: Bool) -> VerifyErr:
  match h_ok s_ok p_ok ctx_ok st_ok:
    case False{} _ _ _ _:
      VErrHash{}
    case True{} False{} _ _ _:
      VErrSig{}
    case True{} True{} False{} _ _:
      VErrPoW{}
    case True{} True{} True{} False{} _:
      VErrContext{}
    case True{} True{} True{} True{} False{}:
      VErrState{}
    case True{} True{} True{} True{} True{}:
      VOk{}

def stage4_ctx_before_crypto(ctx_ok: Bool, h_ok: Bool, s_ok: Bool, p_ok: Bool, st_ok: Bool) -> VerifyErr:
  match ctx_ok:
    case False{}:
      VErrContext{}
    case True{}:
      check_crypto_and_state(h_ok, s_ok, stage4_consult_pow(p_ok), st_ok)

def stage4_verify_order(ctx_first: Bool, ctx_ok: Bool, h_ok: Bool, s_ok: Bool, p_ok: Bool, st_ok: Bool) -> VerifyErr:
  match ctx_first:
    case True{}:
      stage4_ctx_before_crypto(ctx_ok, h_ok, s_ok, p_ok, st_ok)
    case False{}:
      stage4_crypto_before_ctx(h_ok, s_ok, p_ok, ctx_ok, st_ok)

def stage4_verify_item(pv: PreverifiedItem) -> VerifyErr:
  match pv:
    case PVItem{MItem{ctx_ok, _, _, _, st_ok}, pv_h, pv_s, pv_p}:
      stage4_verify_order(stage4_check_context_first(), ctx_ok, pv_h, pv_s, pv_p, st_ok)

def stage4_commit_step(e: VerifyErr, idx: Nat, cont: Nat -> VerifyRes) -> VerifyRes:
  match e:
    case VOk{}:
      cont(1n+idx)
    case other:
      VRes{idx, other}

def stage4_commit_batch_go(pvs: List<&2, PreverifiedItem>, +idx: Nat) -> VerifyRes:
  match pvs:
    case Nil{}:
      VRes{idx, VOk{}}
    case pv <> rest:
      stage4_commit_step(stage4_verify_item(pv), idx, next_i => stage4_commit_batch_go(rest, next_i))

def verify_batch_parallel(xs: List<&2, MomItem>) -> VerifyRes:
  stage4_commit_batch_go(stage2_preverify_batch(xs), 0n)

def all_items_valid(xs: List<&2, MomItem>) -> Bool:
  match xs:
    case Nil{}:
      True{}
    case MItem{c, h, s, p, st} <> rest:
      Bool.and(c, Bool.and(h, Bool.and(s, Bool.and(p, Bool.and(st, all_items_valid(rest))))))

# =============================================================================
# 2. 30-Block Strict `>` Longest-Chain Reorg & Rollback Restoration (spec/08 §2.2)
# =============================================================================

def max_side_chain_rollback() -> Nat:
  30n

def effective_reorg_cap(frontier: Nat, finalized: Nat) -> Nat:
  nat_min(max_side_chain_rollback(), Nat.sub(frontier, finalized))

def reorg_strictly_longer(frontier: Nat, tail: Nat) -> Bool:
  Nat.is_lt(frontier, tail)

type SideBlock is Data:
  SBlk{id: Nat, valid: Bool, tx_confirm: Nat}

type SyncChain is Data:
  SChain{canonical: List<&2, Nat>, mempool: List<&2, Nat>, finalized: Nat}

type ReorgStatus is Data:
  ReorgOk{}
  ReorgErrMisplaced{}
  ReorgErrInconclusive{}
  ReorgErrSideInvalid{origin_peer: Nat}

type ReorgRes is Data:
  RRes{status: ReorgStatus, chain: SyncChain}

def schain_canonical(c: SyncChain) -> List<&2, Nat>:
  match c:
    case SChain{ch, _, _}:
      ch

def schain_mempool(c: SyncChain) -> List<&2, Nat>:
  match c:
    case SChain{_, mp, _}:
      mp

def schain_finalized(c: SyncChain) -> Nat:
  match c:
    case SChain{_, _, fin}:
      fin

def schain_height(c: SyncChain) -> Nat:
  List.length(&2, Nat, schain_canonical(c))

def rres_status(r: ReorgRes) -> ReorgStatus:
  match r:
    case RRes{st, _}:
      st

def rres_chain(r: ReorgRes) -> SyncChain:
  match r:
    case RRes{_, ch}:
      ch

def rstatus_ok(st: ReorgStatus) -> Bool:
  match st:
    case ReorgOk{}:
      True{}
    case _:
      False{}

def side_batch_all_valid(bs: List<&2, SideBlock>) -> Bool:
  match bs:
    case Nil{}:
      True{}
    case SBlk{_, v, _} <> rest:
      Bool.and(v, side_batch_all_valid(rest))

def side_valid_prefix_len(bs: List<&2, SideBlock>) -> Nat:
  match bs:
    case Nil{}:
      0n
    case SBlk{_, valid, _} <> rest:
      match valid:
        case False{}:
          0n
        case True{}:
          1n+side_valid_prefix_len(rest)

type SideApplyRes is Data:
  SAOk{ch: List<&2, Nat>, mp: List<&2, Nat>}
  SAFail{ch: List<&2, Nat>, mp: List<&2, Nat>}

def apply_side_batch(bs: List<&2, SideBlock>, ch: List<&2, Nat>, mp: List<&2, Nat>) -> SideApplyRes:
  match bs:
    case Nil{}:
      SAOk{ch, mp}
    case SBlk{bid, valid, tx_c} <> rest:
      match valid:
        case False{}:
          SAFail{ch, mp}
        case True{}:
          apply_side_batch(rest, bid <> ch, nat_list_remove(mp, tx_c))

# Mutant hooks for rollback restoration on failed side-chain import.
def reorg_restore_chain(orig_ch: List<&2, Nat>, cur_ch: List<&2, Nat>) -> List<&2, Nat>:
  orig_ch

def reorg_restore_mempool(orig_mp: List<&2, Nat>, cur_mp: List<&2, Nat>) -> List<&2, Nat>:
  orig_mp

def reorg_finish_fail(
  prefix_won: Bool,
  orig_ch: List<&2, Nat>,
  orig_mp: List<&2, Nat>,
  cur_ch: List<&2, Nat>,
  cur_mp: List<&2, Nat>,
  fin: Nat,
  origin_peer: Nat
) -> ReorgRes:
  match prefix_won:
    case True{}:
      RRes{ReorgErrSideInvalid{origin_peer}, SChain{cur_ch, cur_mp, fin}}
    case False{}:
      RRes{
        ReorgErrSideInvalid{origin_peer},
        SChain{reorg_restore_chain(orig_ch, cur_ch), reorg_restore_mempool(orig_mp, cur_mp), fin}}

def reorg_finish_apply(
  res: SideApplyRes,
  +orig_ch: List<&2, Nat>,
  orig_mp: List<&2, Nat>,
  fin: Nat,
  origin_peer: Nat
) -> ReorgRes:
  match res:
    case SAOk{new_ch, new_mp}:
      RRes{ReorgOk{}, SChain{new_ch, new_mp, fin}}
    case SAFail{+cur_ch, cur_mp}:
      prefix_won = Nat.is_lt(List.length(&2, Nat, orig_ch), List.length(&2, Nat, cur_ch))
      reorg_finish_fail(prefix_won, orig_ch, orig_mp, cur_ch, cur_mp, fin, origin_peer)

def reorg_check_longer(
  is_longer: Bool,
  +orig_ch: List<&2, Nat>,
  +orig_mp: List<&2, Nat>,
  +fin: Nat,
  depth: Nat,
  side_batch: List<&2, SideBlock>,
  origin_peer: Nat
) -> ReorgRes:
  match is_longer:
    case False{}:
      RRes{ReorgErrInconclusive{}, SChain{orig_ch, orig_mp, fin}}
    case True{}:
      base_ch = nat_list_drop(depth, orig_ch)
      reorg_finish_apply(apply_side_batch(side_batch, base_ch, orig_mp), orig_ch, orig_mp, fin, origin_peer)

def reorg_check_depth(
  depth_ok: Bool,
  orig_ch: List<&2, Nat>,
  orig_mp: List<&2, Nat>,
  fin: Nat,
  frontier: Nat,
  fork_h: Nat,
  depth: Nat,
  +side_batch: List<&2, SideBlock>,
  origin_peer: Nat
) -> ReorgRes:
  match depth_ok:
    case False{}:
      RRes{ReorgErrMisplaced{}, SChain{orig_ch, orig_mp, fin}}
    case True{}:
      tail_h = Nat.add(fork_h, List.length(&2, SideBlock, side_batch))
      reorg_check_longer(reorg_strictly_longer(frontier, tail_h), orig_ch, orig_mp, fin, depth, side_batch, origin_peer)

def reorg_import(
  sc: SyncChain,
  +fork_h: Nat,
  side_batch: List<&2, SideBlock>,
  origin_peer: Nat
) -> ReorgRes:
  match sc:
    case SChain{+ch, mp, +fin}:
      +frontier = List.length(&2, Nat, ch)
      +depth = Nat.sub(frontier, fork_h)
      cap = effective_reorg_cap(frontier, fin)
      depth_ok = Bool.and(Nat.is_le(fork_h, frontier), Nat.is_le(depth, cap))
      reorg_check_depth(depth_ok, ch, mp, fin, frontier, fork_h, depth, side_batch, origin_peer)

# =============================================================================
# 3. Peer Quarantine & Session Attribution (spec/08 §2.2)
# =============================================================================

def quarantine_add_origin(qs: List<&2, Nat>, peer: Nat) -> List<&2, Nat>:
  peer <> qs

def drop_session_origin(cs: List<&2, Nat>, peer: Nat) -> List<&2, Nat>:
  nat_list_remove(cs, peer)

def quarantine_on_reorg_res(qs: List<&2, Nat>, res: ReorgRes) -> List<&2, Nat>:
  match res:
    case RRes{ReorgErrSideInvalid{origin_peer}, _}:
      quarantine_add_origin(qs, origin_peer)
    case _:
      qs

def drop_on_batch_rejected(cs: List<&2, Nat>, vr: VerifyRes, session_origin: Nat) -> List<&2, Nat>:
  match vr:
    case VRes{_, VOk{}}:
      cs
    case _:
      drop_session_origin(cs, session_origin)

# =============================================================================
# 4. RequestBudget (8x Miss Penalty & Burst Disconnect) & PeerDB Two-Tier Eviction
# =============================================================================

# --- 4A. RequestBudget (spec/08 §2.2) ---

def miss_penalty_mult() -> Nat:
  8n

def budget_cost(base_cost: Nat, misses: Nat) -> Nat:
  Nat.add(base_cost, Nat.mul(miss_penalty_mult(), misses))

def budget_refill(debt: Nat, elapsed_secs: Nat, rate: Nat) -> Nat:
  Nat.sub(debt, Nat.mul(elapsed_secs, rate))

def budget_exceeds_burst(new_debt: Nat, burst: Nat) -> Bool:
  Nat.is_lt(burst, new_debt)

type BudgetRes is Data:
  BAllow{debt: Nat}
  BDisconnect{cap: Nat}

def bres_allowed(r: BudgetRes) -> Bool:
  match r:
    case BAllow{_}:
      True{}
    case BDisconnect{_}:
      False{}

def bres_debt(r: BudgetRes) -> Nat:
  match r:
    case BAllow{d}:
      d
    case BDisconnect{c}:
      c

def budget_charge_step(exceeds: Bool, new_debt: Nat, burst: Nat) -> BudgetRes:
  match exceeds:
    case True{}:
      BDisconnect{burst}
    case False{}:
      BAllow{new_debt}

def budget_charge(debt: Nat, base_cost: Nat, misses: Nat, +burst: Nat) -> BudgetRes:
  +new_debt = Nat.add(debt, budget_cost(base_cost, misses))
  budget_charge_step(budget_exceeds_burst(new_debt, burst), new_debt, burst)

# --- 4B. PeerDB Two-Tier Eviction (spec/08 §1.3) ---

type PeerRec is Data:
  PRec{id: Nat, origin: Nat, first_seen: Nat, last_seen: Nat}

def prec_id(p: PeerRec) -> Nat:
  match p:
    case PRec{i, _, _, _}:
      i

def prec_origin(p: PeerRec) -> Nat:
  match p:
    case PRec{_, o, _, _}:
      o

def prec_first(p: PeerRec) -> Nat:
  match p:
    case PRec{_, _, fs, _}:
      fs

def prec_last(p: PeerRec) -> Nat:
  match p:
    case PRec{_, _, _, ls}:
      ls

def prec_eq(a: PeerRec, b: PeerRec) -> Bool:
  match a b:
    case PRec{i1, o1, f1, l1} PRec{i2, o2, f2, l2}:
      Bool.and(Nat.is_eq(i1, i2), Bool.and(Nat.is_eq(o1, o2), Bool.and(Nat.is_eq(f1, f2), Nat.is_eq(l1, l2))))

def peer_mem(ps: List<&2, PeerRec>, +target: PeerRec) -> Bool:
  match ps:
    case Nil{}:
      False{}
    case p <> rest:
      Bool.or(prec_eq(p, target), peer_mem(rest, target))

def peer_id_mem(ps: List<&2, PeerRec>, +pid: Nat) -> Bool:
  match ps:
    case Nil{}:
      False{}
    case PRec{i, _, _, _} <> rest:
      Bool.or(Nat.is_eq(i, pid), peer_id_mem(rest, pid))

def pick_peer_list(c: Bool, t: List<&2, PeerRec>, f: List<&2, PeerRec>) -> List<&2, PeerRec>:
  match c:
    case True{}:
      t
    case False{}:
      f

def peer_remove_id(ps: List<&2, PeerRec>, +pid: Nat) -> List<&2, PeerRec>:
  match ps:
    case Nil{}:
      Nil{}
    case PRec{+i, o, fs, ls} <> rest:
      +rest1 = peer_remove_id(rest, pid)
      pick_peer_list(Nat.is_eq(i, pid), rest1, PRec{i, o, fs, ls} <> rest1)

def origin_count(ps: List<&2, PeerRec>, +orig: Nat) -> Nat:
  match ps:
    case Nil{}:
      0n
    case PRec{_, o, _, _} <> rest:
      Nat.add(pick_nat(Nat.is_eq(o, orig), 1n, 0n), origin_count(rest, orig))

# Newcomer iff age < est_age <=> now < first_seen + est_age.
def peer_is_newcomer(now: Nat, est_age: Nat, p: PeerRec) -> Bool:
  Nat.is_lt(now, Nat.add(prec_first(p), est_age))

def all_established(ps: List<&2, PeerRec>, +now: Nat, +est_age: Nat) -> Bool:
  match ps:
    case Nil{}:
      True{}
    case p <> rest:
      Bool.and(Bool.not(peer_is_newcomer(now, est_age, p)), all_established(rest, now, est_age))

def any_newcomer(ps: List<&2, PeerRec>, +now: Nat, +est_age: Nat) -> Bool:
  match ps:
    case Nil{}:
      False{}
    case p <> rest:
      Bool.or(peer_is_newcomer(now, est_age, p), any_newcomer(rest, now, est_age))

def peerdb_prefer_newcomer_tier() -> Bool:
  True{}

def established_better_cmp(c: Cmp, c_last: Nat, b_last: Nat) -> Bool:
  match c:
    case LT{}:
      True{}
    case GT{}:
      False{}
    case EQ{}:
      Nat.is_lt(c_last, b_last)

def established_better(c_cnt: Nat, b_cnt: Nat, c_last: Nat, b_last: Nat) -> Bool:
  established_better_cmp(Nat.cmp(b_cnt, c_cnt), c_last, b_last)

def peer_better_step(
  prefer_new: Bool,
  c_new: Bool,
  b_new: Bool,
  c_first: Nat,
  b_first: Nat,
  c_cnt: Nat,
  b_cnt: Nat,
  c_last: Nat,
  b_last: Nat
) -> Bool:
  match prefer_new c_new b_new:
    case True{} True{} False{}:
      True{}
    case True{} False{} True{}:
      False{}
    case True{} True{} True{}:
      Nat.is_lt(b_first, c_first)
    case True{} False{} False{}:
      established_better(c_cnt, b_cnt, c_last, b_last)
    case False{} _ _:
      established_better(c_cnt, b_cnt, c_last, b_last)

def peer_better_victim(
  +all: List<&2, PeerRec>,
  +now: Nat,
  +est_age: Nat,
  +cand: PeerRec,
  +best: PeerRec
) -> Bool:
  peer_better_step(
    peerdb_prefer_newcomer_tier(),
    peer_is_newcomer(now, est_age, cand),
    peer_is_newcomer(now, est_age, best),
    prec_first(cand),
    prec_first(best),
    origin_count(all, prec_origin(cand)),
    origin_count(all, prec_origin(best)),
    prec_last(cand),
    prec_last(best))

def pick_peer(c: Bool, t: PeerRec, f: PeerRec) -> PeerRec:
  match c:
    case True{}:
      t
    case False{}:
      f

def peerdb_fold_victim(
  rest: List<&2, PeerRec>,
  +all: List<&2, PeerRec>,
  +now: Nat,
  +est_age: Nat,
  +best: PeerRec
) -> PeerRec:
  match rest:
    case Nil{}:
      best
    case +cand <> tail:
      next_best = pick_peer(peer_better_victim(all, now, est_age, cand, best), cand, best)
      peerdb_fold_victim(tail, all, now, est_age, next_best)

def peerdb_select_victim(
  +head: PeerRec,
  +tail: List<&2, PeerRec>,
  now: Nat,
  est_age: Nat
) -> PeerRec:
  peerdb_fold_victim(tail, head <> tail, now, est_age, head)

# --- 4C. Broadcast Fanout: min(N, 10 + floor(sqrt(N - 10))) (spec/08 §2.2) ---

def isqrt_go(fuel: Nat, +k: Nat, +n: Nat) -> Nat:
  match fuel:
    case 0n:
      k
    case 1n+fp:
      pick_nat(Nat.is_le(Nat.mul(1n+k, 1n+k), n), isqrt_go(fp, 1n+k, n), k)

def isqrt(+n: Nat) -> Nat:
  isqrt_go(n, 0n, n)

def broadcast_full_count(+n: Nat) -> Nat:
  pick_nat(Nat.is_le(n, 10n), n, nat_min(n, Nat.add(10n, isqrt(Nat.sub(n, 10n)))))

# =============================================================================
# 5. End-to-End Concrete Verification Story
# =============================================================================

def story_sync_reorg() -> Bool:
  # 1. Stage-2 parallel pre-verify matches serial & preserves Context-before-Hash precedence
  +batch = {[MItem{True{}, True{}, True{}, True{}, True{}}, MItem{False{}, False{}, True{}, True{}, True{}}] : List<&2, MomItem>}
  +vp = verify_batch_parallel(batch)
  vs = verify_batch_serial(batch)
  s1 = Bool.and(verify_res_eq(vp, vs), Bool.and(Nat.is_eq(vres_idx(vp), 1n), verify_err_eq(vres_err(vp), VErrContext{})))

  # 2. Reorg: equal height refused, failed side-chain restores canonical + mempool & quarantines origin only
  +sc0 = {SChain{[2n, 1n], [10n, 20n], 1n} : SyncChain}
  r_eq = reorg_import(sc0, 1n, [SBlk{3n, True{}, 10n}], 7n)
  +r_fail = reorg_import(sc0, 1n, [SBlk{3n, True{}, 10n}, SBlk{4n, False{}, 20n}], 7n)
  +r_ok = reorg_import(sc0, 1n, [SBlk{3n, True{}, 10n}, SBlk{4n, True{}, 30n}], 8n)
  +qs1 = quarantine_on_reorg_res([3n], r_fail)
  +cs1 = drop_on_batch_rejected([5n, 7n, 9n], vp, 7n)
  s2 = Bool.and(
    Bool.and(Bool.not(rstatus_ok(rres_status(r_eq))), Bool.not(rstatus_ok(rres_status(r_fail)))),
    Bool.and(
      Bool.and(Nat.is_eq(schain_height(rres_chain(r_fail)), 2n), nat_list_mem(schain_mempool(rres_chain(r_fail)), 10n)),
      Bool.and(Bool.and(rstatus_ok(rres_status(r_ok)), Nat.is_eq(schain_height(rres_chain(r_ok)), 3n)),
        Bool.and(Bool.and(nat_list_mem(qs1, 7n), Bool.not(nat_list_mem(qs1, 8n))),
          Bool.and(Bool.not(nat_list_mem(cs1, 7n)), nat_list_mem(cs1, 9n))))))

  # 3. RequestBudget 8x miss penalty + burst disconnect
  +b1 = budget_charge(0n, 2n, 3n, 30n)
  b2 = budget_charge(bres_debt(b1), 1n, 1n, 30n)
  s3 = Bool.and(Bool.and(bres_allowed(b1), Nat.is_eq(bres_debt(b1), 26n)), Bool.not(bres_allowed(b2)))

  # 4. PeerDB two-tier eviction: youngest newcomer before established; largest origin oldest-seen when all established
  p_est = {PRec{1n, 1n, 0n, 2n} : PeerRec}
  p_new1 = {PRec{2n, 2n, 10n, 12n} : PeerRec}
  p_new2 = {PRec{3n, 3n, 14n, 15n} : PeerRec}
  v_new = peerdb_select_victim(p_est, [p_new1, p_new2], 16n, 8n)
  e1 = {PRec{4n, 1n, 0n, 12n} : PeerRec}
  e2 = {PRec{5n, 2n, 0n, 10n} : PeerRec}
  e3 = {PRec{6n, 2n, 0n, 5n} : PeerRec}
  v_est = peerdb_select_victim(e1, [e2, e3], 16n, 8n)
  s4 = Bool.and(Nat.is_eq(prec_id(v_new), 3n), Nat.is_eq(prec_id(v_est), 6n))

  Bool.and(s1, Bool.and(s2, Bool.and(s3, s4)))
