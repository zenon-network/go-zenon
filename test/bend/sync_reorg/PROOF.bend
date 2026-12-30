import Base
import ../common/arith.bend as Arith
import ./model.bend as M
import ./LAWS.bend as Laws

# Constructive proofs for all 5 Phase 6 consensus laws in test/bend/sync_reorg/LAWS.bend.
# Zero @unsafe, zero ?TODO, zero mutual recursion, strict left-to-right structural termination.

# =============================================================================
# Section 0: Shared Proof Combinators & Nat/Bool Lemmas
# =============================================================================

law dup_k:
  for -A: Type
  for -a: A
  for -b: A
  for -R: Type
  for e: {a == b : A}
  ({a == b : A} -> {a == b : A} -> R) -> R

def dup_k(A, a, b, R, e):
  %e : ({a == _ : A} -> {a == _ : A} -> R) -> R
  k => k({==}, {==})

law and_k:
  for a: Bool
  for b: Bool
  for -R: Type
  for h: {Bool.and(a, b) == True{} : Bool}
  ({a == True{} : Bool} -> {b == True{} : Bool} -> R) -> R

def and_k(a, b, R, h):
  match a:
    case True{}:
      k => k({==}, h)
    case False{}:
      Arith.absurd(({False{} == True{} : Bool} -> {b == True{} : Bool} -> R) -> R, Arith.bool_false_ne_true(h))

def pair_elim(-A: Type, -B: Type, -R: Type, p: A & B, k: A -> B -> R) -> R:
  match p:
    case (a, b):
      k(a, b)

def cong(-A: Type, -B: Type, -a: A, -b: A, -f: A -> B, e: {a == b : A}) -> {f(a) == f(b) : B}:
  %e : {f(a) == f(_) : B}
  {==}

law bool_and_false_r:
  for a: Bool
  for b: Bool
  for hb: {b == False{} : Bool}
  {Bool.and(a, b) == False{} : Bool}

def bool_and_false_r(a, b, hb):
  match a:
    case True{}:
      hb
    case False{}:
      {==}

law bool_and_assoc:
  for a: Bool
  for b: Bool
  for c: Bool
  {Bool.and(Bool.and(a, b), c) == Bool.and(a, Bool.and(b, c)) : Bool}

def bool_and_assoc(a, b, c):
  match a:
    case True{}:
      {==}
    case False{}:
      {==}

law bool_or_false_l:
  for a: Bool
  for b: Bool
  for ha: {a == False{} : Bool}
  {Bool.or(a, b) == b : Bool}

def bool_or_false_l(a, b, ha):
  %Equal.sym(Bool, a, False{}, ha) : {Bool.or(_, b) == b : Bool}
  {==}

law bool_or_idem:
  for a: Bool
  for b: Bool
  {Bool.or(a, Bool.or(a, b)) == Bool.or(a, b) : Bool}

def bool_or_idem(a, b):
  match a:
    case True{}:
      {==}
    case False{}:
      {==}

law nat_lt_not_le_bool:
  for a: Nat
  for b: Nat
  for h: {Nat.is_lt(a, b) == True{} : Bool}
  {Nat.is_le(b, a) == False{} : Bool}

def nat_lt_not_le_bool(a, b, h):
  match a b:
    case 0n 0n:
      Arith.absurd({Nat.is_le(0n, 0n) == False{} : Bool}, Arith.bool_false_ne_true(h))
    case 0n 1n+_:
      {==}
    case 1n+ap 0n:
      Arith.absurd({Nat.is_le(0n, 1n+ap) == False{} : Bool}, Arith.bool_false_ne_true(h))
    case 1n+ap 1n+bp:
      nat_lt_not_le_bool(ap, bp, h)

law nat_le_not_lt_bool:
  for a: Nat
  for b: Nat
  for h: {Nat.is_le(a, b) == True{} : Bool}
  {Nat.is_lt(b, a) == False{} : Bool}

def nat_le_not_lt_bool(a, b, h):
  match a b:
    case 0n 0n:
      {==}
    case 0n 1n+_:
      {==}
    case 1n+ap 0n:
      Arith.absurd({Nat.is_lt(0n, 1n+ap) == False{} : Bool}, Arith.bool_false_ne_true(h))
    case 1n+ap 1n+bp:
      nat_le_not_lt_bool(ap, bp, h)

law nat_le_lt_trans:
  for a: Nat
  for b: Nat
  for c: Nat
  for hab: {Nat.is_le(a, b) == True{} : Bool}
  for hbc: {Nat.is_lt(b, c) == True{} : Bool}
  {Nat.is_lt(a, c) == True{} : Bool}

def nat_le_lt_trans(a, b, c, hab, hbc):
  match a b c:
    case 0n 0n 0n:
      hbc
    case 0n 0n 1n+_:
      {==}
    case 0n 1n+_ 0n:
      hbc
    case 0n 1n+_ 1n+_:
      {==}
    case 1n+ap 0n _:
      Arith.absurd({Nat.is_lt(1n+ap, c) == True{} : Bool}, Arith.bool_false_ne_true(hab))
    case 1n+ap 1n+bp 0n:
      Arith.absurd({Nat.is_lt(1n+ap, 0n) == True{} : Bool}, Arith.bool_false_ne_true(hbc))
    case 1n+ap 1n+bp 1n+cp:
      nat_le_lt_trans(ap, bp, cp, hab, hbc)

law nat_min_le_l_go:
  for c: Bool
  for +a: Nat
  for +b: Nat
  for hc: {Nat.is_le(a, b) == c : Bool}
  {Nat.is_le(M.pick_nat(c, a, b), a) == True{} : Bool}

def nat_min_le_l_go(c, a, b, hc):
  match c:
    case True{}:
      Arith.nat_le_refl(a)
    case False{}:
      Arith.nat_lt_implies_le(b, a, Arith.nat_le_false_implies_lt(a, b, hc))

law nat_min_le_l:
  for +a: Nat
  for +b: Nat
  {Nat.is_le(M.nat_min(a, b), a) == True{} : Bool}

def nat_min_le_l(a, b):
  nat_min_le_l_go(Nat.is_le(a, b), a, b, {==})

law nat_min_le_r_go:
  for c: Bool
  for +a: Nat
  for +b: Nat
  for hc: {Nat.is_le(a, b) == c : Bool}
  {Nat.is_le(M.pick_nat(c, a, b), b) == True{} : Bool}

def nat_min_le_r_go(c, a, b, hc):
  match c:
    case True{}:
      hc
    case False{}:
      Arith.nat_le_refl(b)

law nat_min_le_r:
  for +a: Nat
  for +b: Nat
  {Nat.is_le(M.nat_min(a, b), b) == True{} : Bool}

def nat_min_le_r(a, b):
  nat_min_le_r_go(Nat.is_le(a, b), a, b, {==})

law nat_le_min_iff_l_go:
  for xa: Bool
  for +x: Nat
  for +a: Nat
  for +b: Nat
  for hxa: {Nat.is_le(x, a) == xa : Bool}
  for hab: {Nat.is_le(a, b) == True{} : Bool}
  {xa == Bool.and(xa, Nat.is_le(x, b)) : Bool}

def nat_le_min_iff_l_go(xa, x, a, b, hxa, hab):
  match xa:
    case True{}:
      Equal.sym(Bool, Nat.is_le(x, b), True{}, Arith.nat_le_trans(x, a, b, hxa, hab))
    case False{}:
      {==}

law nat_le_min_iff_r_go:
  for xb: Bool
  for +x: Nat
  for +a: Nat
  for +b: Nat
  for hxb: {Nat.is_le(x, b) == xb : Bool}
  for hba: {Nat.is_le(b, a) == True{} : Bool}
  {xb == Bool.and(Nat.is_le(x, a), xb) : Bool}

def nat_le_min_iff_r_go(xb, x, a, b, hxb, hba):
  match xb:
    case True{}:
      hxa = Arith.nat_le_trans(x, b, a, hxb, hba)
      Equal.sym(Bool, Bool.and(Nat.is_le(x, a), True{}), True{},
        Arith.bool_and_intro(Nat.is_le(x, a), True{}, hxa, {==}))
    case False{}:
      Equal.sym(Bool, Bool.and(Nat.is_le(x, a), False{}), False{},
        bool_and_false_r(Nat.is_le(x, a), False{}, {==}))

law nat_le_min_iff_go:
  for c: Bool
  for +x: Nat
  for +a: Nat
  for +b: Nat
  for hc: {Nat.is_le(a, b) == c : Bool}
  {Nat.is_le(x, M.pick_nat(c, a, b)) == Bool.and(Nat.is_le(x, a), Nat.is_le(x, b)) : Bool}

def nat_le_min_iff_go(c, x, a, b, hc):
  match c:
    case True{}:
      nat_le_min_iff_l_go(Nat.is_le(x, a), x, a, b, {==}, hc)
    case False{}:
      hba = Arith.nat_lt_implies_le(b, a, Arith.nat_le_false_implies_lt(a, b, hc))
      nat_le_min_iff_r_go(Nat.is_le(x, b), x, a, b, {==}, hba)

law nat_le_min_iff:
  for +x: Nat
  for +a: Nat
  for +b: Nat
  {Nat.is_le(x, M.nat_min(a, b)) == Bool.and(Nat.is_le(x, a), Nat.is_le(x, b)) : Bool}

def nat_le_min_iff(x, a, b):
  nat_le_min_iff_go(Nat.is_le(a, b), x, a, b, {==})

law nat_sub_le:
  for +a: Nat
  for +b: Nat
  {Nat.is_le(Nat.sub(a, b), a) == True{} : Bool}

def nat_sub_le(a, b):
  match a b:
    case 0n _:
      {==}
    case 1n+ap 0n:
      Arith.nat_le_refl(ap)
    case 1n+ap 1n+bp:
      Arith.nat_le_trans(Nat.sub(ap, bp), ap, 1n+ap, nat_sub_le(ap, bp), Arith.nat_lt_implies_le(ap, 1n+ap, Arith.nat_lt_succ_self(ap)))

law nat_sub_lt_anti_r:
  for +a: Nat
  for +b: Nat
  for +c: Nat
  for hbc: {Nat.is_lt(b, c) == True{} : Bool}
  for hca: {Nat.is_le(c, a) == True{} : Bool}
  {Nat.is_lt(Nat.sub(a, c), Nat.sub(a, b)) == True{} : Bool}

def nat_sub_lt_anti_r(a, b, c, hbc, hca):
  match a b c:
    case 0n 0n 0n:
      Arith.absurd({Nat.is_lt(0n, 0n) == True{} : Bool}, Arith.bool_false_ne_true(hbc))
    case 0n 1n+_ 0n:
      Arith.absurd({Nat.is_lt(0n, 0n) == True{} : Bool}, Arith.bool_false_ne_true(hbc))
    case 0n _ 1n+cp:
      Arith.absurd({Nat.is_lt(0n, 0n) == True{} : Bool}, Arith.bool_false_ne_true(hca))
    case 1n+ap 0n 0n:
      Arith.absurd({Nat.is_lt(Nat.sub(1n+ap, 0n), 1n+ap) == True{} : Bool}, Arith.bool_false_ne_true(hbc))
    case 1n+ap 0n 1n+cp:
      e1 = Arith.nat_lt_succ_le(Nat.sub(ap, cp), ap)
      Equal.trans(Bool, Nat.is_lt(Nat.sub(ap, cp), 1n+ap), Nat.is_le(Nat.sub(ap, cp), ap), True{}, e1, nat_sub_le(ap, cp))
    case 1n+ap 1n+bp 0n:
      Arith.absurd({Nat.is_lt(Nat.sub(1n+ap, 0n), Nat.sub(ap, bp)) == True{} : Bool}, Arith.bool_false_ne_true(hbc))
    case 1n+ap 1n+bp 1n+cp:
      nat_sub_lt_anti_r(ap, bp, cp, hbc, hca)

law nat_sub_sub_le:
  for +a: Nat
  for +b: Nat
  for h: {Nat.is_le(b, a) == True{} : Bool}
  {Nat.sub(a, Nat.sub(a, b)) == b : Nat}

def nat_sub_sub_le(a, b, h):
  e1 = Equal.sym(Nat, Nat.add(b, Nat.sub(a, b)), a, Arith.nat_le_add_sub(a, b, h))
  e2 = cong(Nat, Nat, a, Nat.add(b, Nat.sub(a, b)), x => Nat.sub(x, Nat.sub(a, b)), e1)
  Equal.trans(Nat, Nat.sub(a, Nat.sub(a, b)), Nat.sub(Nat.add(b, Nat.sub(a, b)), Nat.sub(a, b)), b, e2, Arith.add_sub_cancel_r(b, Nat.sub(a, b)))

# =============================================================================
# Section 1: Laws 1-2 (Stage-2 Parallel Pre-Verification vs Serial Equivalence)
# =============================================================================

law stage4_verify_matches_serial:
  for +m: M.MomItem
  {M.stage4_verify_item(M.stage2_preverify_item(m)) == M.verify_item_serial(m) : M.VerifyErr}

def stage4_verify_matches_serial(m):
  match m:
    case M.MItem{ctx_ok, _, _, _, _}:
      match ctx_ok:
        case False{}:
          {==}
        case True{}:
          {==}

law step_fn_eq:
  for e: M.VerifyErr
  for +idx: Nat
  for f: Nat -> M.VerifyRes
  for g: Nat -> M.VerifyRes
  for hf: {f(1n+idx) == g(1n+idx) : M.VerifyRes}
  {M.stage4_commit_step(e, idx, f) == M.verify_batch_serial_step(e, idx, g) : M.VerifyRes}

def step_fn_eq(e, idx, f, g, hf):
  match e:
    case M.VOk{}:
      hf
    case M.VErrContext{}:
      {==}
    case M.VErrHash{}:
      {==}
    case M.VErrSig{}:
      {==}
    case M.VErrPoW{}:
      {==}
    case M.VErrState{}:
      {==}

law verify_batch_parallel_go_eq:
  for +xs: List<&2, M.MomItem>
  for +idx: Nat
  {M.stage4_commit_batch_go(M.stage2_preverify_batch(xs), idx) == M.verify_batch_serial_go(xs, idx) : M.VerifyRes}

def verify_batch_parallel_go_eq(xs, idx):
  match xs:
    case Nil{}:
      {==}
    case +m <> +rest:
      em = stage4_verify_matches_serial(m)
      e1 = cong(M.VerifyErr, M.VerifyRes,
        M.stage4_verify_item(M.stage2_preverify_item(m)),
        M.verify_item_serial(m),
        ev => M.stage4_commit_step(ev, idx, next_i => M.stage4_commit_batch_go(M.stage2_preverify_batch(rest), next_i)),
        em)
      e2 = step_fn_eq(
        M.verify_item_serial(m),
        idx,
        next_i => M.stage4_commit_batch_go(M.stage2_preverify_batch(rest), next_i),
        next_i => M.verify_batch_serial_go(rest, next_i),
        verify_batch_parallel_go_eq(rest, 1n+idx))
      Equal.trans(M.VerifyRes,
        M.stage4_commit_step(M.stage4_verify_item(M.stage2_preverify_item(m)), idx, next_i => M.stage4_commit_batch_go(M.stage2_preverify_batch(rest), next_i)),
        M.stage4_commit_step(M.verify_item_serial(m), idx, next_i => M.stage4_commit_batch_go(M.stage2_preverify_batch(rest), next_i)),
        M.verify_batch_serial_step(M.verify_item_serial(m), idx, next_i => M.verify_batch_serial_go(rest, next_i)),
        e1, e2)

law serial_batch_all_valid_go:
  for +xs: List<&2, M.MomItem>
  for +idx: Nat
  for hv: {M.all_items_valid(xs) == True{} : Bool}
  {M.verify_batch_serial_go(xs, idx) == M.VRes{Nat.add(idx, List.length(&2, M.MomItem, xs)), M.VOk{}} : M.VerifyRes}

def serial_batch_all_valid_go(xs, idx, hv):
  match xs:
    case Nil{}:
      cong(Nat, M.VerifyRes, idx, Nat.add(idx, 0n), i => M.VRes{i, M.VOk{}},
        Equal.sym(Nat, Nat.add(idx, 0n), idx, Arith.add_zero_r(idx)))
    case M.MItem{c, h, s, p, st} <> +rest:
      match c h s p st:
        case True{} True{} True{} True{} True{}:
          Equal.trans(M.VerifyRes,
            M.verify_batch_serial_go(rest, 1n+idx),
            M.VRes{Nat.add(1n+idx, List.length(&2, M.MomItem, rest)), M.VOk{}},
            M.VRes{Nat.add(idx, 1n+List.length(&2, M.MomItem, rest)), M.VOk{}},
            serial_batch_all_valid_go(rest, 1n+idx, hv),
            cong(Nat, M.VerifyRes,
              1n+Nat.add(idx, List.length(&2, M.MomItem, rest)),
              Nat.add(idx, 1n+List.length(&2, M.MomItem, rest)),
              i => M.VRes{i, M.VOk{}},
              Equal.sym(Nat, Nat.add(idx, 1n+List.length(&2, M.MomItem, rest)), 1n+Nat.add(idx, List.length(&2, M.MomItem, rest)), Arith.add_succ_r(idx, List.length(&2, M.MomItem, rest)))))
        case False{} _ _ _ _:
          Arith.absurd(
            {M.verify_batch_serial_go(M.MItem{False{}, h, s, p, st} <> rest, idx) == M.VRes{Nat.add(idx, 1n+List.length(&2, M.MomItem, rest)), M.VOk{}} : M.VerifyRes},
            Arith.bool_false_ne_true(hv))
        case True{} False{} _ _ _:
          Arith.absurd(
            {M.verify_batch_serial_go(M.MItem{True{}, False{}, s, p, st} <> rest, idx) == M.VRes{Nat.add(idx, 1n+List.length(&2, M.MomItem, rest)), M.VOk{}} : M.VerifyRes},
            Arith.bool_false_ne_true(hv))
        case True{} True{} False{} _ _:
          Arith.absurd(
            {M.verify_batch_serial_go(M.MItem{True{}, True{}, False{}, p, st} <> rest, idx) == M.VRes{Nat.add(idx, 1n+List.length(&2, M.MomItem, rest)), M.VOk{}} : M.VerifyRes},
            Arith.bool_false_ne_true(hv))
        case True{} True{} True{} False{} _:
          Arith.absurd(
            {M.verify_batch_serial_go(M.MItem{True{}, True{}, True{}, False{}, st} <> rest, idx) == M.VRes{Nat.add(idx, 1n+List.length(&2, M.MomItem, rest)), M.VOk{}} : M.VerifyRes},
            Arith.bool_false_ne_true(hv))
        case True{} True{} True{} True{} False{}:
          Arith.absurd(
            {M.verify_batch_serial_go(M.MItem{True{}, True{}, True{}, True{}, False{}} <> rest, idx) == M.VRes{Nat.add(idx, 1n+List.length(&2, M.MomItem, rest)), M.VOk{}} : M.VerifyRes},
            Arith.bool_false_ne_true(hv))

# Law 1
def Laws.parallel_preverify_matches_serial(xs):
  (verify_batch_parallel_go_eq(xs, 0n),
   hv => Equal.trans(M.VerifyRes,
     M.verify_batch_parallel(xs),
     M.verify_batch_serial(xs),
     M.VRes{List.length(&2, M.MomItem, xs), M.VOk{}},
     verify_batch_parallel_go_eq(xs, 0n),
     serial_batch_all_valid_go(xs, 0n, hv)))

# Law 2
def Laws.parallel_error_precedence_context_before_crypto(h_ok, s_ok, p_ok, st_ok, rest):
  {==}

# =============================================================================
# Section 2: Laws 3-4 (30-Block Reorg, FinalityWatermark & Atomic Rollback)
# =============================================================================

law reorg_finish_fail_not_ok:
  for b: Bool
  for +orig_ch: List<&2, Nat>
  for +orig_mp: List<&2, Nat>
  for +cur_ch: List<&2, Nat>
  for +cur_mp: List<&2, Nat>
  for +fin: Nat
  for +origin_peer: Nat
  {M.rstatus_ok(M.rres_status(M.reorg_finish_fail(b, orig_ch, orig_mp, cur_ch, cur_mp, fin, origin_peer)))
   == False{} : Bool}

def reorg_finish_fail_not_ok(b, orig_ch, orig_mp, cur_ch, cur_mp, fin, origin_peer):
  match b:
    case True{}:
      {==}
    case False{}:
      {==}

law apply_side_ok_iff:
  for +side: List<&2, M.SideBlock>
  for +cur_ch: List<&2, Nat>
  for +cur_mp: List<&2, Nat>
  for +orig_ch: List<&2, Nat>
  for +orig_mp: List<&2, Nat>
  for +fin: Nat
  for +origin_peer: Nat
  {M.rstatus_ok(M.rres_status(M.reorg_finish_apply(M.apply_side_batch(side, cur_ch, cur_mp), orig_ch, orig_mp, fin, origin_peer)))
   == M.side_batch_all_valid(side) : Bool}

def apply_side_ok_iff(side, cur_ch, cur_mp, orig_ch, orig_mp, fin, origin_peer):
  match side:
    case Nil{}:
      {==}
    case M.SBlk{bid, valid, tx_c} <> rest:
      match valid:
        case False{}:
          reorg_finish_fail_not_ok(
            Nat.is_lt(List.length(&2, Nat, orig_ch), List.length(&2, Nat, cur_ch)),
            orig_ch, orig_mp, cur_ch, cur_mp, fin, origin_peer)
        case True{}:
          apply_side_ok_iff(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c), orig_ch, orig_mp, fin, origin_peer)

law reorg_check_longer_ok_iff:
  for is_longer: Bool
  for +orig_ch: List<&2, Nat>
  for +orig_mp: List<&2, Nat>
  for +fin: Nat
  for +depth: Nat
  for +side: List<&2, M.SideBlock>
  for +origin_peer: Nat
  {M.rstatus_ok(M.rres_status(M.reorg_check_longer(is_longer, orig_ch, orig_mp, fin, depth, side, origin_peer)))
   == Bool.and(is_longer, M.side_batch_all_valid(side)) : Bool}

def reorg_check_longer_ok_iff(is_longer, orig_ch, orig_mp, fin, depth, side, origin_peer):
  match is_longer:
    case False{}:
      {==}
    case True{}:
      apply_side_ok_iff(side, M.nat_list_drop(depth, orig_ch), orig_mp, orig_ch, orig_mp, fin, origin_peer)

law reorg_check_depth_ok_iff:
  for depth_ok: Bool
  for +orig_ch: List<&2, Nat>
  for +orig_mp: List<&2, Nat>
  for +fin: Nat
  for +frontier: Nat
  for +fork_h: Nat
  for +depth: Nat
  for +side: List<&2, M.SideBlock>
  for +origin_peer: Nat
  {M.rstatus_ok(M.rres_status(M.reorg_check_depth(depth_ok, orig_ch, orig_mp, fin, frontier, fork_h, depth, side, origin_peer)))
   == Bool.and(depth_ok, Bool.and(Nat.is_lt(frontier, Nat.add(fork_h, List.length(&2, M.SideBlock, side))), M.side_batch_all_valid(side))) : Bool}

def reorg_check_depth_ok_iff(depth_ok, orig_ch, orig_mp, fin, frontier, fork_h, depth, side, origin_peer):
  match depth_ok:
    case False{}:
      {==}
    case True{}:
      reorg_check_longer_ok_iff(Nat.is_lt(frontier, Nat.add(fork_h, List.length(&2, M.SideBlock, side))), orig_ch, orig_mp, fin, depth, side, origin_peer)

law reorg_misplaced_dispatch:
  for b_gt_fr: Bool
  for b_deep: Bool
  for +ch: List<&2, Nat>
  for +mp: List<&2, Nat>
  for +fin: Nat
  for +fork_h: Nat
  for +side: List<&2, M.SideBlock>
  for +origin_peer: Nat
  for h_gt_fr: {Nat.is_lt(List.length(&2, Nat, ch), fork_h) == b_gt_fr : Bool}
  for h_deep: {Nat.is_lt(30n, Nat.sub(List.length(&2, Nat, ch), fork_h)) == b_deep : Bool}
  for h_or: {Bool.or(b_gt_fr, Bool.or(b_deep, Nat.is_lt(Nat.sub(List.length(&2, Nat, ch), fin), Nat.sub(List.length(&2, Nat, ch), fork_h)))) == True{} : Bool}
  {M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer)
   == M.RRes{M.ReorgErrMisplaced{}, M.SChain{ch, mp, fin}} : M.ReorgRes}

def reorg_misplaced_dispatch(b_gt_fr, b_deep, ch, mp, fin, fork_h, side, origin_peer, h_gt_fr, h_deep, h_or):
  match b_gt_fr b_deep:
    case True{} _:
      +frontier = List.length(&2, Nat, ch)
      +depth = Nat.sub(frontier, fork_h)
      +cap = M.effective_reorg_cap(frontier, fin)
      h_not_le = nat_lt_not_le_bool(frontier, fork_h, h_gt_fr)
      h_ok_f = cong(Bool, Bool, Nat.is_le(fork_h, frontier), False{}, b => Bool.and(b, Nat.is_le(depth, cap)), h_not_le)
      cong(Bool, M.ReorgRes,
        Bool.and(Nat.is_le(fork_h, frontier), Nat.is_le(depth, cap)),
        False{},
        b => M.reorg_check_depth(b, ch, mp, fin, frontier, fork_h, depth, side, origin_peer),
        h_ok_f)
    case False{} True{}:
      +frontier = List.length(&2, Nat, ch)
      +depth = Nat.sub(frontier, fork_h)
      +cap = M.effective_reorg_cap(frontier, fin)
      h_cap_lt = nat_le_lt_trans(cap, 30n, depth, nat_min_le_l(30n, Nat.sub(frontier, fin)), h_deep)
      h_not_le = nat_lt_not_le_bool(cap, depth, h_cap_lt)
      h_ok_f = bool_and_false_r(Nat.is_le(fork_h, frontier), Nat.is_le(depth, cap), h_not_le)
      cong(Bool, M.ReorgRes,
        Bool.and(Nat.is_le(fork_h, frontier), Nat.is_le(depth, cap)),
        False{},
        b => M.reorg_check_depth(b, ch, mp, fin, frontier, fork_h, depth, side, origin_peer),
        h_ok_f)
    case False{} False{}:
      +frontier = List.length(&2, Nat, ch)
      +depth = Nat.sub(frontier, fork_h)
      +cap = M.effective_reorg_cap(frontier, fin)
      h_cap_lt = nat_le_lt_trans(cap, Nat.sub(frontier, fin), depth, nat_min_le_r(30n, Nat.sub(frontier, fin)), h_or)
      h_not_le = nat_lt_not_le_bool(cap, depth, h_cap_lt)
      h_ok_f = bool_and_false_r(Nat.is_le(fork_h, frontier), Nat.is_le(depth, cap), h_not_le)
      cong(Bool, M.ReorgRes,
        Bool.and(Nat.is_le(fork_h, frontier), Nat.is_le(depth, cap)),
        False{},
        b => M.reorg_check_depth(b, ch, mp, fin, frontier, fork_h, depth, side, origin_peer),
        h_ok_f)

law len_drop:
  for n: Nat
  for xs: List<&2, Nat>
  {List.length(&2, Nat, M.nat_list_drop(n, xs)) == Nat.sub(List.length(&2, Nat, xs), n) : Nat}

def len_drop(n, xs):
  match n xs:
    case 0n _:
      Equal.sym(Nat, Nat.sub(List.length(&2, Nat, xs), 0n), List.length(&2, Nat, xs), Arith.sub_zero_r(List.length(&2, Nat, xs)))
    case 1n+_ Nil{}:
      {==}
    case 1n+np _ <> rest:
      len_drop(np, rest)

law apply_side_ok_props:
  for +side: List<&2, M.SideBlock>
  for +cur_ch: List<&2, Nat>
  for +cur_mp: List<&2, Nat>
  for +orig_ch: List<&2, Nat>
  for +orig_mp: List<&2, Nat>
  for +fin: Nat
  for +origin_peer: Nat
  for h_good: {M.side_batch_all_valid(side) == True{} : Bool}
  {M.rres_status(M.reorg_finish_apply(M.apply_side_batch(side, cur_ch, cur_mp), orig_ch, orig_mp, fin, origin_peer))
   == M.ReorgOk{} : M.ReorgStatus}
  & {M.schain_height(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(side, cur_ch, cur_mp), orig_ch, orig_mp, fin, origin_peer)))
     == Nat.add(List.length(&2, Nat, cur_ch), List.length(&2, M.SideBlock, side)) : Nat}
  & {M.schain_finalized(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(side, cur_ch, cur_mp), orig_ch, orig_mp, fin, origin_peer)))
     == fin : Nat}

def apply_side_ok_props(side, cur_ch, cur_mp, orig_ch, orig_mp, fin, origin_peer, h_good):
  match side:
    case Nil{}:
      ({==},
       (Equal.sym(Nat, Nat.add(List.length(&2, Nat, cur_ch), 0n), List.length(&2, Nat, cur_ch), Arith.add_zero_r(List.length(&2, Nat, cur_ch))),
        {==}))
    case M.SBlk{bid, valid, tx_c} <> +rest:
      match valid:
        case False{}:
          +fail_res = M.reorg_finish_fail(
            Nat.is_lt(List.length(&2, Nat, orig_ch), List.length(&2, Nat, cur_ch)),
            orig_ch, orig_mp, cur_ch, cur_mp, fin, origin_peer)
          Arith.absurd(
            {M.rres_status(fail_res) == M.ReorgOk{} : M.ReorgStatus}
            & {M.schain_height(M.rres_chain(fail_res)) == Nat.add(List.length(&2, Nat, cur_ch), 1n+List.length(&2, M.SideBlock, rest)) : Nat}
            & {M.schain_finalized(M.rres_chain(fail_res)) == fin : Nat},
            Arith.bool_false_ne_true(h_good))
        case True{}:
          ih = apply_side_ok_props(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c), orig_ch, orig_mp, fin, origin_peer, h_good)
          pair_elim(
            {M.rres_status(M.reorg_finish_apply(M.apply_side_batch(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c)), orig_ch, orig_mp, fin, origin_peer)) == M.ReorgOk{} : M.ReorgStatus},
            {M.schain_height(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c)), orig_ch, orig_mp, fin, origin_peer))) == 1n+Nat.add(List.length(&2, Nat, cur_ch), List.length(&2, M.SideBlock, rest)) : Nat}
            & {M.schain_finalized(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c)), orig_ch, orig_mp, fin, origin_peer))) == fin : Nat},
            {M.rres_status(M.reorg_finish_apply(M.apply_side_batch(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c)), orig_ch, orig_mp, fin, origin_peer)) == M.ReorgOk{} : M.ReorgStatus}
            & {M.schain_height(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c)), orig_ch, orig_mp, fin, origin_peer))) == Nat.add(List.length(&2, Nat, cur_ch), 1n+List.length(&2, M.SideBlock, rest)) : Nat}
            & {M.schain_finalized(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c)), orig_ch, orig_mp, fin, origin_peer))) == fin : Nat},
            ih,
            p_st => rest_p => pair_elim(
              {M.schain_height(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c)), orig_ch, orig_mp, fin, origin_peer))) == 1n+Nat.add(List.length(&2, Nat, cur_ch), List.length(&2, M.SideBlock, rest)) : Nat},
              {M.schain_finalized(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c)), orig_ch, orig_mp, fin, origin_peer))) == fin : Nat},
              {M.rres_status(M.reorg_finish_apply(M.apply_side_batch(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c)), orig_ch, orig_mp, fin, origin_peer)) == M.ReorgOk{} : M.ReorgStatus}
              & {M.schain_height(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c)), orig_ch, orig_mp, fin, origin_peer))) == Nat.add(List.length(&2, Nat, cur_ch), 1n+List.length(&2, M.SideBlock, rest)) : Nat}
              & {M.schain_finalized(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c)), orig_ch, orig_mp, fin, origin_peer))) == fin : Nat},
              rest_p,
              p_h => p_fin =>
                (p_st,
                 (Equal.trans(Nat,
                    M.schain_height(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c)), orig_ch, orig_mp, fin, origin_peer))),
                    1n+Nat.add(List.length(&2, Nat, cur_ch), List.length(&2, M.SideBlock, rest)),
                    Nat.add(List.length(&2, Nat, cur_ch), 1n+List.length(&2, M.SideBlock, rest)),
                    p_h,
                    Equal.sym(Nat, Nat.add(List.length(&2, Nat, cur_ch), 1n+List.length(&2, M.SideBlock, rest)), 1n+Nat.add(List.length(&2, Nat, cur_ch), List.length(&2, M.SideBlock, rest)), Arith.add_succ_r(List.length(&2, Nat, cur_ch), List.length(&2, M.SideBlock, rest)))),
                  p_fin))))

law reorg_inconclusive_proof:
  for +ch: List<&2, Nat>
  for +mp: List<&2, Nat>
  for +fin: Nat
  for +fork_h: Nat
  for +side: List<&2, M.SideBlock>
  for +origin_peer: Nat
  for h_fork: {Nat.is_le(fork_h, List.length(&2, Nat, ch)) == True{} : Bool}
  for h_depth: {Nat.is_le(Nat.sub(List.length(&2, Nat, ch), fork_h), M.effective_reorg_cap(List.length(&2, Nat, ch), fin)) == True{} : Bool}
  for h_short: {Nat.is_le(Nat.add(fork_h, List.length(&2, M.SideBlock, side)), List.length(&2, Nat, ch)) == True{} : Bool}
  {M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer)
   == M.RRes{M.ReorgErrInconclusive{}, M.SChain{ch, mp, fin}} : M.ReorgRes}

def reorg_inconclusive_proof(ch, mp, fin, fork_h, side, origin_peer, h_fork, h_depth, h_short):
  +frontier = List.length(&2, Nat, ch)
  +depth = Nat.sub(frontier, fork_h)
  +cap = M.effective_reorg_cap(frontier, fin)
  +tail_h = Nat.add(fork_h, List.length(&2, M.SideBlock, side))
  h_ok_t = Arith.bool_and_intro(Nat.is_le(fork_h, frontier), Nat.is_le(depth, cap), h_fork, h_depth)
  e1 = cong(Bool, M.ReorgRes,
    Bool.and(Nat.is_le(fork_h, frontier), Nat.is_le(depth, cap)),
    True{},
    b => M.reorg_check_depth(b, ch, mp, fin, frontier, fork_h, depth, side, origin_peer),
    h_ok_t)
  h_not_lt = nat_le_not_lt_bool(tail_h, frontier, h_short)
  e2 = cong(Bool, M.ReorgRes,
    Nat.is_lt(frontier, tail_h),
    False{},
    b => M.reorg_check_longer(b, ch, mp, fin, depth, side, origin_peer),
    h_not_lt)
  Equal.trans(M.ReorgRes,
    M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer),
    M.reorg_check_longer(Nat.is_lt(frontier, tail_h), ch, mp, fin, depth, side, origin_peer),
    M.RRes{M.ReorgErrInconclusive{}, M.SChain{ch, mp, fin}},
    e1, e2)

law reorg_commit_proof:
  for +ch: List<&2, Nat>
  for +mp: List<&2, Nat>
  for +fin: Nat
  for +fork_h: Nat
  for +side: List<&2, M.SideBlock>
  for +origin_peer: Nat
  for h_fork: {Nat.is_le(fork_h, List.length(&2, Nat, ch)) == True{} : Bool}
  for h_depth: {Nat.is_le(Nat.sub(List.length(&2, Nat, ch), fork_h), M.effective_reorg_cap(List.length(&2, Nat, ch), fin)) == True{} : Bool}
  for h_long: {Nat.is_lt(List.length(&2, Nat, ch), Nat.add(fork_h, List.length(&2, M.SideBlock, side))) == True{} : Bool}
  for h_good: {M.side_batch_all_valid(side) == True{} : Bool}
  {M.rres_status(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer)) == M.ReorgOk{} : M.ReorgStatus}
  & {M.schain_height(M.rres_chain(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer)))
     == Nat.add(fork_h, List.length(&2, M.SideBlock, side)) : Nat}
  & {M.schain_finalized(M.rres_chain(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer))) == fin : Nat}

def reorg_commit_proof(ch, mp, fin, fork_h, side, origin_peer, h_fork, h_depth, h_long, h_good):
  +frontier = List.length(&2, Nat, ch)
  +depth = Nat.sub(frontier, fork_h)
  +cap = M.effective_reorg_cap(frontier, fin)
  +tail_h = Nat.add(fork_h, List.length(&2, M.SideBlock, side))
  +base_ch = M.nat_list_drop(depth, ch)
  dup_k(Bool, Nat.is_le(fork_h, frontier), True{},
    {M.rres_status(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer)) == M.ReorgOk{} : M.ReorgStatus}
    & {M.schain_height(M.rres_chain(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer))) == tail_h : Nat}
    & {M.schain_finalized(M.rres_chain(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer))) == fin : Nat},
    h_fork,
    hf1 => hf2 =>
      h_ok_t = Arith.bool_and_intro(Nat.is_le(fork_h, frontier), Nat.is_le(depth, cap), hf1, h_depth)
      e1 = cong(Bool, M.ReorgRes,
        Bool.and(Nat.is_le(fork_h, frontier), Nat.is_le(depth, cap)),
        True{},
        b => M.reorg_check_depth(b, ch, mp, fin, frontier, fork_h, depth, side, origin_peer),
        h_ok_t)
      e2 = cong(Bool, M.ReorgRes,
        Nat.is_lt(frontier, tail_h),
        True{},
        b => M.reorg_check_longer(b, ch, mp, fin, depth, side, origin_peer),
        h_long)
      e_res = Equal.trans(M.ReorgRes,
        M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer),
        M.reorg_check_longer(Nat.is_lt(frontier, tail_h), ch, mp, fin, depth, side, origin_peer),
        M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer),
        e1, e2)
      e_base_len = Equal.trans(Nat,
        List.length(&2, Nat, base_ch),
        Nat.sub(frontier, depth),
        fork_h,
        len_drop(depth, ch),
        nat_sub_sub_le(frontier, fork_h, hf2))
      props = apply_side_ok_props(side, base_ch, mp, ch, mp, fin, origin_peer, h_good)
      %Equal.sym(M.ReorgRes,
        M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer),
        M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer),
        e_res) : {M.rres_status(_) == M.ReorgOk{} : M.ReorgStatus}
                 & {M.schain_height(M.rres_chain(_)) == tail_h : Nat}
                 & {M.schain_finalized(M.rres_chain(_)) == fin : Nat}
      pair_elim(
        {M.rres_status(M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer)) == M.ReorgOk{} : M.ReorgStatus},
        {M.schain_height(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer))) == Nat.add(List.length(&2, Nat, base_ch), List.length(&2, M.SideBlock, side)) : Nat}
        & {M.schain_finalized(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer))) == fin : Nat},
        {M.rres_status(M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer)) == M.ReorgOk{} : M.ReorgStatus}
        & {M.schain_height(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer))) == tail_h : Nat}
        & {M.schain_finalized(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer))) == fin : Nat},
        props,
        p_st => rest_p => pair_elim(
          {M.schain_height(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer))) == Nat.add(List.length(&2, Nat, base_ch), List.length(&2, M.SideBlock, side)) : Nat},
          {M.schain_finalized(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer))) == fin : Nat},
          {M.rres_status(M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer)) == M.ReorgOk{} : M.ReorgStatus}
          & {M.schain_height(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer))) == tail_h : Nat}
          & {M.schain_finalized(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer))) == fin : Nat},
          rest_p,
          p_h => p_fin =>
            (p_st,
             (Equal.trans(Nat,
                M.schain_height(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer))),
                Nat.add(List.length(&2, Nat, base_ch), List.length(&2, M.SideBlock, side)),
                tail_h,
                p_h,
                cong(Nat, Nat, List.length(&2, Nat, base_ch), fork_h, x => Nat.add(x, List.length(&2, M.SideBlock, side)), e_base_len)),
              p_fin)))))

# Law 3
def Laws.reorg_import_iff_spec(ch, mp, fin, fork_h, side, origin_peer):
  +frontier = List.length(&2, Nat, ch)
  +depth = Nat.sub(frontier, fork_h)
  +cap = M.effective_reorg_cap(frontier, fin)
  +tail_h = Nat.add(fork_h, List.length(&2, M.SideBlock, side))
  +rest_cond = Bool.and(Nat.is_lt(frontier, tail_h), M.side_batch_all_valid(side))
  p_cap_30 = nat_min_le_l(30n, Nat.sub(frontier, fin))
  p_cap_fin = nat_min_le_r(30n, Nat.sub(frontier, fin))
  e_ok1 = reorg_check_depth_ok_iff(Bool.and(Nat.is_le(fork_h, frontier), Nat.is_le(depth, cap)), ch, mp, fin, frontier, fork_h, depth, side, origin_peer)
  e_ok2 = bool_and_assoc(Nat.is_le(fork_h, frontier), Nat.is_le(depth, cap), rest_cond)
  e_ok3 = cong(Bool, Bool,
    Nat.is_le(depth, cap),
    Bool.and(Nat.is_le(depth, 30n), Nat.is_le(depth, Nat.sub(frontier, fin))),
    b => Bool.and(Nat.is_le(fork_h, frontier), Bool.and(b, rest_cond)),
    nat_le_min_iff(depth, 30n, Nat.sub(frontier, fin)))
  e_ok4 = cong(Bool, Bool,
    Bool.and(Bool.and(Nat.is_le(depth, 30n), Nat.is_le(depth, Nat.sub(frontier, fin))), rest_cond),
    Bool.and(Nat.is_le(depth, 30n), Bool.and(Nat.is_le(depth, Nat.sub(frontier, fin)), rest_cond)),
    b => Bool.and(Nat.is_le(fork_h, frontier), b),
    bool_and_assoc(Nat.is_le(depth, 30n), Nat.is_le(depth, Nat.sub(frontier, fin)), rest_cond))
  p_iff = Equal.trans(Bool,
    M.rstatus_ok(M.rres_status(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer))),
    Bool.and(Nat.is_le(fork_h, frontier), Bool.and(Nat.is_le(depth, cap), rest_cond)),
    Bool.and(Nat.is_le(fork_h, frontier), Bool.and(Nat.is_le(depth, 30n), Bool.and(Nat.is_le(depth, Nat.sub(frontier, fin)), rest_cond))),
    Equal.trans(Bool,
      M.rstatus_ok(M.rres_status(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer))),
      Bool.and(Bool.and(Nat.is_le(fork_h, frontier), Nat.is_le(depth, cap)), rest_cond),
      Bool.and(Nat.is_le(fork_h, frontier), Bool.and(Nat.is_le(depth, cap), rest_cond)),
      e_ok1, e_ok2),
    Equal.trans(Bool,
      Bool.and(Nat.is_le(fork_h, frontier), Bool.and(Nat.is_le(depth, cap), rest_cond)),
      Bool.and(Nat.is_le(fork_h, frontier), Bool.and(Bool.and(Nat.is_le(depth, 30n), Nat.is_le(depth, Nat.sub(frontier, fin))), rest_cond)),
      Bool.and(Nat.is_le(fork_h, frontier), Bool.and(Nat.is_le(depth, 30n), Bool.and(Nat.is_le(depth, Nat.sub(frontier, fin)), rest_cond))),
      e_ok3, e_ok4))
  (p_cap_30,
   (p_cap_fin,
    (p_iff,
     (h_or => reorg_misplaced_dispatch(Nat.is_lt(frontier, fork_h), Nat.is_lt(30n, depth), ch, mp, fin, fork_h, side, origin_peer, {==}, {==}, h_or),
      (h_fork => h_depth => h_short => reorg_inconclusive_proof(ch, mp, fin, fork_h, side, origin_peer, h_fork, h_depth, h_short),
       h_fork => h_depth => h_long => h_good => reorg_commit_proof(ch, mp, fin, fork_h, side, origin_peer, h_fork, h_depth, h_long, h_good))))))

law apply_side_fail_restores:
  for +side: List<&2, M.SideBlock>
  for +cur_ch: List<&2, Nat>
  for +cur_mp: List<&2, Nat>
  for +orig_ch: List<&2, Nat>
  for +orig_mp: List<&2, Nat>
  for +fin: Nat
  for +origin_peer: Nat
  for h_bad: {M.side_batch_all_valid(side) == False{} : Bool}
  for h_short: {Nat.is_le(Nat.add(List.length(&2, Nat, cur_ch), M.side_valid_prefix_len(side)), List.length(&2, Nat, orig_ch)) == True{} : Bool}
  {M.reorg_finish_apply(M.apply_side_batch(side, cur_ch, cur_mp), orig_ch, orig_mp, fin, origin_peer)
   == M.RRes{M.ReorgErrSideInvalid{origin_peer}, M.SChain{orig_ch, orig_mp, fin}} : M.ReorgRes}

def apply_side_fail_restores(side, cur_ch, cur_mp, orig_ch, orig_mp, fin, origin_peer, h_bad, h_short):
  match side:
    case Nil{}:
      Arith.absurd(
        {M.RRes{M.ReorgOk{}, M.SChain{cur_ch, cur_mp, fin}} == M.RRes{M.ReorgErrSideInvalid{origin_peer}, M.SChain{orig_ch, orig_mp, fin}} : M.ReorgRes},
        Arith.bool_true_ne_false(h_bad))
    case M.SBlk{bid, valid, tx_c} <> +rest:
      match valid:
        case False{}:
          h_le = Equal.trans(Bool,
            Nat.is_le(List.length(&2, Nat, cur_ch), List.length(&2, Nat, orig_ch)),
            Nat.is_le(Nat.add(List.length(&2, Nat, cur_ch), 0n), List.length(&2, Nat, orig_ch)),
            True{},
            Equal.sym(Bool,
              Nat.is_le(Nat.add(List.length(&2, Nat, cur_ch), 0n), List.length(&2, Nat, orig_ch)),
              Nat.is_le(List.length(&2, Nat, cur_ch), List.length(&2, Nat, orig_ch)),
              cong(Nat, Bool, Nat.add(List.length(&2, Nat, cur_ch), 0n), List.length(&2, Nat, cur_ch), x => Nat.is_le(x, List.length(&2, Nat, orig_ch)), Arith.add_zero_r(List.length(&2, Nat, cur_ch)))),
            h_short)
          h_not_lt = nat_le_not_lt_bool(List.length(&2, Nat, cur_ch), List.length(&2, Nat, orig_ch), h_le)
          cong(Bool, M.ReorgRes,
            Nat.is_lt(List.length(&2, Nat, orig_ch), List.length(&2, Nat, cur_ch)),
            False{},
            b => M.reorg_finish_fail(b, orig_ch, orig_mp, cur_ch, cur_mp, fin, origin_peer),
            h_not_lt)
        case True{}:
          h_short_next = Equal.trans(Bool,
            Nat.is_le(1n+Nat.add(List.length(&2, Nat, cur_ch), M.side_valid_prefix_len(rest)), List.length(&2, Nat, orig_ch)),
            Nat.is_le(Nat.add(List.length(&2, Nat, cur_ch), 1n+M.side_valid_prefix_len(rest)), List.length(&2, Nat, orig_ch)),
            True{},
            Equal.sym(Bool,
              Nat.is_le(Nat.add(List.length(&2, Nat, cur_ch), 1n+M.side_valid_prefix_len(rest)), List.length(&2, Nat, orig_ch)),
              Nat.is_le(1n+Nat.add(List.length(&2, Nat, cur_ch), M.side_valid_prefix_len(rest)), List.length(&2, Nat, orig_ch)),
              cong(Nat, Bool,
                Nat.add(List.length(&2, Nat, cur_ch), 1n+M.side_valid_prefix_len(rest)),
                1n+Nat.add(List.length(&2, Nat, cur_ch), M.side_valid_prefix_len(rest)),
                x => Nat.is_le(x, List.length(&2, Nat, orig_ch)),
                Arith.add_succ_r(List.length(&2, Nat, cur_ch), M.side_valid_prefix_len(rest)))),
            h_short)
          apply_side_fail_restores(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c), orig_ch, orig_mp, fin, origin_peer, h_bad, h_short_next)

law apply_side_fail_wins:
  for +side: List<&2, M.SideBlock>
  for +cur_ch: List<&2, Nat>
  for +cur_mp: List<&2, Nat>
  for +orig_ch: List<&2, Nat>
  for +orig_mp: List<&2, Nat>
  for +fin: Nat
  for +origin_peer: Nat
  for h_bad: {M.side_batch_all_valid(side) == False{} : Bool}
  for h_win: {Nat.is_lt(List.length(&2, Nat, orig_ch), Nat.add(List.length(&2, Nat, cur_ch), M.side_valid_prefix_len(side))) == True{} : Bool}
  {M.rres_status(M.reorg_finish_apply(M.apply_side_batch(side, cur_ch, cur_mp), orig_ch, orig_mp, fin, origin_peer))
   == M.ReorgErrSideInvalid{origin_peer} : M.ReorgStatus}
  & {M.schain_height(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(side, cur_ch, cur_mp), orig_ch, orig_mp, fin, origin_peer)))
     == Nat.add(List.length(&2, Nat, cur_ch), M.side_valid_prefix_len(side)) : Nat}
  & {M.schain_finalized(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(side, cur_ch, cur_mp), orig_ch, orig_mp, fin, origin_peer)))
     == fin : Nat}

def apply_side_fail_wins(side, cur_ch, cur_mp, orig_ch, orig_mp, fin, origin_peer, h_bad, h_win):
  match side:
    case Nil{}:
      Arith.absurd(
        {M.ReorgOk{} == M.ReorgErrSideInvalid{origin_peer} : M.ReorgStatus}
        & {List.length(&2, Nat, cur_ch) == Nat.add(List.length(&2, Nat, cur_ch), 0n) : Nat}
        & {fin == fin : Nat},
        Arith.bool_true_ne_false(h_bad))
    case M.SBlk{bid, valid, tx_c} <> +rest:
      match valid:
        case False{}:
          h_lt = Equal.trans(Bool,
            Nat.is_lt(List.length(&2, Nat, orig_ch), List.length(&2, Nat, cur_ch)),
            Nat.is_lt(List.length(&2, Nat, orig_ch), Nat.add(List.length(&2, Nat, cur_ch), 0n)),
            True{},
            Equal.sym(Bool,
              Nat.is_lt(List.length(&2, Nat, orig_ch), Nat.add(List.length(&2, Nat, cur_ch), 0n)),
              Nat.is_lt(List.length(&2, Nat, orig_ch), List.length(&2, Nat, cur_ch)),
              cong(Nat, Bool, Nat.add(List.length(&2, Nat, cur_ch), 0n), List.length(&2, Nat, cur_ch), x => Nat.is_lt(List.length(&2, Nat, orig_ch), x), Arith.add_zero_r(List.length(&2, Nat, cur_ch)))),
            h_win)
          e_res = cong(Bool, M.ReorgRes,
            Nat.is_lt(List.length(&2, Nat, orig_ch), List.length(&2, Nat, cur_ch)),
            True{},
            b => M.reorg_finish_fail(b, orig_ch, orig_mp, cur_ch, cur_mp, fin, origin_peer),
            h_lt)
          %Equal.sym(M.ReorgRes,
            M.reorg_finish_fail(Nat.is_lt(List.length(&2, Nat, orig_ch), List.length(&2, Nat, cur_ch)), orig_ch, orig_mp, cur_ch, cur_mp, fin, origin_peer),
            M.RRes{M.ReorgErrSideInvalid{origin_peer}, M.SChain{cur_ch, cur_mp, fin}},
            e_res) : {M.rres_status(_) == M.ReorgErrSideInvalid{origin_peer} : M.ReorgStatus}
                     & {M.schain_height(M.rres_chain(_)) == Nat.add(List.length(&2, Nat, cur_ch), 0n) : Nat}
                     & {M.schain_finalized(M.rres_chain(_)) == fin : Nat}
          ({==},
           (Equal.sym(Nat, Nat.add(List.length(&2, Nat, cur_ch), 0n), List.length(&2, Nat, cur_ch), Arith.add_zero_r(List.length(&2, Nat, cur_ch))),
            {==}))
        case True{}:
          h_win_next = Equal.trans(Bool,
            Nat.is_lt(List.length(&2, Nat, orig_ch), 1n+Nat.add(List.length(&2, Nat, cur_ch), M.side_valid_prefix_len(rest))),
            Nat.is_lt(List.length(&2, Nat, orig_ch), Nat.add(List.length(&2, Nat, cur_ch), 1n+M.side_valid_prefix_len(rest))),
            True{},
            Equal.sym(Bool,
              Nat.is_lt(List.length(&2, Nat, orig_ch), Nat.add(List.length(&2, Nat, cur_ch), 1n+M.side_valid_prefix_len(rest))),
              Nat.is_lt(List.length(&2, Nat, orig_ch), 1n+Nat.add(List.length(&2, Nat, cur_ch), M.side_valid_prefix_len(rest))),
              cong(Nat, Bool,
                Nat.add(List.length(&2, Nat, cur_ch), 1n+M.side_valid_prefix_len(rest)),
                1n+Nat.add(List.length(&2, Nat, cur_ch), M.side_valid_prefix_len(rest)),
                x => Nat.is_lt(List.length(&2, Nat, orig_ch), x),
                Arith.add_succ_r(List.length(&2, Nat, cur_ch), M.side_valid_prefix_len(rest)))),
            h_win)
          ih = apply_side_fail_wins(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c), orig_ch, orig_mp, fin, origin_peer, h_bad, h_win_next)
          pair_elim(
            {M.rres_status(M.reorg_finish_apply(M.apply_side_batch(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c)), orig_ch, orig_mp, fin, origin_peer)) == M.ReorgErrSideInvalid{origin_peer} : M.ReorgStatus},
            {M.schain_height(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c)), orig_ch, orig_mp, fin, origin_peer))) == 1n+Nat.add(List.length(&2, Nat, cur_ch), M.side_valid_prefix_len(rest)) : Nat}
            & {M.schain_finalized(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c)), orig_ch, orig_mp, fin, origin_peer))) == fin : Nat},
            {M.rres_status(M.reorg_finish_apply(M.apply_side_batch(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c)), orig_ch, orig_mp, fin, origin_peer)) == M.ReorgErrSideInvalid{origin_peer} : M.ReorgStatus}
            & {M.schain_height(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c)), orig_ch, orig_mp, fin, origin_peer))) == Nat.add(List.length(&2, Nat, cur_ch), 1n+M.side_valid_prefix_len(rest)) : Nat}
            & {M.schain_finalized(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c)), orig_ch, orig_mp, fin, origin_peer))) == fin : Nat},
            ih,
            p_st => rest_p => pair_elim(
              {M.schain_height(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c)), orig_ch, orig_mp, fin, origin_peer))) == 1n+Nat.add(List.length(&2, Nat, cur_ch), M.side_valid_prefix_len(rest)) : Nat},
              {M.schain_finalized(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c)), orig_ch, orig_mp, fin, origin_peer))) == fin : Nat},
              {M.rres_status(M.reorg_finish_apply(M.apply_side_batch(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c)), orig_ch, orig_mp, fin, origin_peer)) == M.ReorgErrSideInvalid{origin_peer} : M.ReorgStatus}
              & {M.schain_height(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c)), orig_ch, orig_mp, fin, origin_peer))) == Nat.add(List.length(&2, Nat, cur_ch), 1n+M.side_valid_prefix_len(rest)) : Nat}
              & {M.schain_finalized(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c)), orig_ch, orig_mp, fin, origin_peer))) == fin : Nat},
              rest_p,
              p_h => p_fin =>
                (p_st,
                 (Equal.trans(Nat,
                    M.schain_height(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(rest, bid <> cur_ch, M.nat_list_remove(cur_mp, tx_c)), orig_ch, orig_mp, fin, origin_peer))),
                    1n+Nat.add(List.length(&2, Nat, cur_ch), M.side_valid_prefix_len(rest)),
                    Nat.add(List.length(&2, Nat, cur_ch), 1n+M.side_valid_prefix_len(rest)),
                    p_h,
                    Equal.sym(Nat, Nat.add(List.length(&2, Nat, cur_ch), 1n+M.side_valid_prefix_len(rest)), 1n+Nat.add(List.length(&2, Nat, cur_ch), M.side_valid_prefix_len(rest)), Arith.add_succ_r(List.length(&2, Nat, cur_ch), M.side_valid_prefix_len(rest)))),
                  p_fin))))

# Law 4
def Laws.reorg_failed_side_batch_restores_canonical_and_mempool(ch, mp, fin, fork_h, side, origin_peer, h_fork, h_depth, h_long, h_bad):
  +frontier = List.length(&2, Nat, ch)
  +depth = Nat.sub(frontier, fork_h)
  +cap = M.effective_reorg_cap(frontier, fin)
  +tail_h = Nat.add(fork_h, List.length(&2, M.SideBlock, side))
  +pref_h = Nat.add(fork_h, M.side_valid_prefix_len(side))
  +base_ch = M.nat_list_drop(depth, ch)
  dup_k(Bool, Nat.is_le(fork_h, frontier), True{},
    ({Nat.is_le(pref_h, frontier) == True{} : Bool}
     -> {M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer)
         == M.RRes{M.ReorgErrSideInvalid{origin_peer}, M.SChain{ch, mp, fin}} : M.ReorgRes})
    & ({Nat.is_lt(frontier, pref_h) == True{} : Bool}
       -> ({M.rres_status(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer))
            == M.ReorgErrSideInvalid{origin_peer} : M.ReorgStatus}
           & {M.schain_height(M.rres_chain(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer)))
              == pref_h : Nat}
           & {M.schain_finalized(M.rres_chain(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer)))
              == fin : Nat})),
    h_fork,
    hf1 => hf2 =>
      h_ok_t = Arith.bool_and_intro(Nat.is_le(fork_h, frontier), Nat.is_le(depth, cap), hf1, h_depth)
      e1 = cong(Bool, M.ReorgRes,
        Bool.and(Nat.is_le(fork_h, frontier), Nat.is_le(depth, cap)),
        True{},
        b => M.reorg_check_depth(b, ch, mp, fin, frontier, fork_h, depth, side, origin_peer),
        h_ok_t)
      e2 = cong(Bool, M.ReorgRes,
        Nat.is_lt(frontier, tail_h),
        True{},
        b => M.reorg_check_longer(b, ch, mp, fin, depth, side, origin_peer),
        h_long)
      e_res = Equal.trans(M.ReorgRes,
        M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer),
        M.reorg_check_longer(Nat.is_lt(frontier, tail_h), ch, mp, fin, depth, side, origin_peer),
        M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer),
        e1, e2)
      e_base_len = Equal.trans(Nat,
        List.length(&2, Nat, base_ch),
        Nat.sub(frontier, depth),
        fork_h,
        len_drop(depth, ch),
        nat_sub_sub_le(frontier, fork_h, hf2))
      dup_k(M.ReorgRes,
        M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer),
        M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer),
        ({Nat.is_le(pref_h, frontier) == True{} : Bool}
         -> {M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer)
             == M.RRes{M.ReorgErrSideInvalid{origin_peer}, M.SChain{ch, mp, fin}} : M.ReorgRes})
        & ({Nat.is_lt(frontier, pref_h) == True{} : Bool}
           -> ({M.rres_status(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer))
                == M.ReorgErrSideInvalid{origin_peer} : M.ReorgStatus}
               & {M.schain_height(M.rres_chain(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer)))
                  == pref_h : Nat}
               & {M.schain_finalized(M.rres_chain(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer)))
                  == fin : Nat})),
        e_res,
        er1 => er2 =>
          dup_k(Nat, List.length(&2, Nat, base_ch), fork_h,
            ({Nat.is_le(pref_h, frontier) == True{} : Bool}
             -> {M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer)
                 == M.RRes{M.ReorgErrSideInvalid{origin_peer}, M.SChain{ch, mp, fin}} : M.ReorgRes})
            & ({Nat.is_lt(frontier, pref_h) == True{} : Bool}
               -> ({M.rres_status(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer))
                    == M.ReorgErrSideInvalid{origin_peer} : M.ReorgStatus}
                   & {M.schain_height(M.rres_chain(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer)))
                      == pref_h : Nat}
                   & {M.schain_finalized(M.rres_chain(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer)))
                      == fin : Nat})),
            e_base_len,
            eb1 => eb2 =>
              dup_k(Bool, M.side_batch_all_valid(side), False{},
                ({Nat.is_le(pref_h, frontier) == True{} : Bool}
                 -> {M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer)
                     == M.RRes{M.ReorgErrSideInvalid{origin_peer}, M.SChain{ch, mp, fin}} : M.ReorgRes})
                & ({Nat.is_lt(frontier, pref_h) == True{} : Bool}
                   -> ({M.rres_status(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer))
                        == M.ReorgErrSideInvalid{origin_peer} : M.ReorgStatus}
                       & {M.schain_height(M.rres_chain(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer)))
                          == pref_h : Nat}
                       & {M.schain_finalized(M.rres_chain(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer)))
                          == fin : Nat})),
                h_bad,
                hb1 => hb2 =>
                  (h_short =>
                    h_short_base = Equal.trans(Bool,
                      Nat.is_le(Nat.add(List.length(&2, Nat, base_ch), M.side_valid_prefix_len(side)), frontier),
                      Nat.is_le(pref_h, frontier),
                      True{},
                      cong(Nat, Bool, List.length(&2, Nat, base_ch), fork_h, x => Nat.is_le(Nat.add(x, M.side_valid_prefix_len(side)), frontier), eb1),
                      h_short)
                    Equal.trans(M.ReorgRes,
                      M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer),
                      M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer),
                      M.RRes{M.ReorgErrSideInvalid{origin_peer}, M.SChain{ch, mp, fin}},
                      er1,
                      apply_side_fail_restores(side, base_ch, mp, ch, mp, fin, origin_peer, hb1, h_short_base)),
                   h_win =>
                    dup_k(Nat, List.length(&2, Nat, base_ch), fork_h,
                      {M.rres_status(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer))
                       == M.ReorgErrSideInvalid{origin_peer} : M.ReorgStatus}
                      & {M.schain_height(M.rres_chain(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer)))
                         == pref_h : Nat}
                      & {M.schain_finalized(M.rres_chain(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer)))
                         == fin : Nat},
                      eb2,
                      eb2a => eb2b =>
                        h_win_base = Equal.trans(Bool,
                          Nat.is_lt(frontier, Nat.add(List.length(&2, Nat, base_ch), M.side_valid_prefix_len(side))),
                          Nat.is_lt(frontier, pref_h),
                          True{},
                          cong(Nat, Bool, List.length(&2, Nat, base_ch), fork_h, x => Nat.is_lt(frontier, Nat.add(x, M.side_valid_prefix_len(side))), eb2a),
                          h_win)
                        props = apply_side_fail_wins(side, base_ch, mp, ch, mp, fin, origin_peer, hb2, h_win_base)
                        %Equal.sym(M.ReorgRes,
                          M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer),
                          M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer),
                          er2) : {M.rres_status(_) == M.ReorgErrSideInvalid{origin_peer} : M.ReorgStatus}
                                 & {M.schain_height(M.rres_chain(_)) == pref_h : Nat}
                                 & {M.schain_finalized(M.rres_chain(_)) == fin : Nat}
                        pair_elim(
                          {M.rres_status(M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer)) == M.ReorgErrSideInvalid{origin_peer} : M.ReorgStatus},
                          {M.schain_height(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer))) == Nat.add(List.length(&2, Nat, base_ch), M.side_valid_prefix_len(side)) : Nat}
                          & {M.schain_finalized(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer))) == fin : Nat},
                          {M.rres_status(M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer)) == M.ReorgErrSideInvalid{origin_peer} : M.ReorgStatus}
                          & {M.schain_height(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer))) == pref_h : Nat}
                          & {M.schain_finalized(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer))) == fin : Nat},
                          props,
                          p_st => rest_p => pair_elim(
                            {M.schain_height(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer))) == Nat.add(List.length(&2, Nat, base_ch), M.side_valid_prefix_len(side)) : Nat},
                            {M.schain_finalized(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer))) == fin : Nat},
                            {M.rres_status(M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer)) == M.ReorgErrSideInvalid{origin_peer} : M.ReorgStatus}
                            & {M.schain_height(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer))) == pref_h : Nat}
                            & {M.schain_finalized(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer))) == fin : Nat},
                            rest_p,
                            p_h => p_fin =>
                              (p_st,
                               (Equal.trans(Nat,
                                  M.schain_height(M.rres_chain(M.reorg_finish_apply(M.apply_side_batch(side, base_ch, mp), ch, mp, fin, origin_peer))),
                                  Nat.add(List.length(&2, Nat, base_ch), M.side_valid_prefix_len(side)),
                                  pref_h,
                                  p_h,
                                  cong(Nat, Nat, List.length(&2, Nat, base_ch), fork_h, x => Nat.add(x, M.side_valid_prefix_len(side)), eb2b)),
                                p_fin))))))))))

# =============================================================================
# Section 3: Law 5 (Peer Quarantine & Session Penalty Attribution)
# =============================================================================

law nat_list_remove_mem_self_step:
  for c: Bool
  for +x: Nat
  for +rest1: List<&2, Nat>
  for +target: Nat
  for hc: {Nat.is_eq(x, target) == c : Bool}
  for hih: {M.nat_list_mem(rest1, target) == False{} : Bool}
  {M.nat_list_mem(M.pick_nat_list(c, rest1, x <> rest1), target) == False{} : Bool}

def nat_list_remove_mem_self_step(c, x, rest1, target, hc, hih):
  match c:
    case True{}:
      hih
    case False{}:
      Equal.trans(Bool, Bool.or(Nat.is_eq(x, target), M.nat_list_mem(rest1, target)), M.nat_list_mem(rest1, target), False{},
        bool_or_false_l(Nat.is_eq(x, target), M.nat_list_mem(rest1, target), hc),
        hih)

law nat_list_remove_mem_self:
  for +cs: List<&2, Nat>
  for +target: Nat
  {M.nat_list_mem(M.nat_list_remove(cs, target), target) == False{} : Bool}

def nat_list_remove_mem_self(cs, target):
  match cs:
    case Nil{}:
      {==}
    case +x <> +rest:
      nat_list_remove_mem_self_step(Nat.is_eq(x, target), x, M.nat_list_remove(rest, target), target, {==}, nat_list_remove_mem_self(rest, target))

law nat_list_remove_mem_other_step:
  for c: Bool
  for +x: Nat
  for +rest: List<&2, Nat>
  for +rest1: List<&2, Nat>
  for +target: Nat
  for +other: Nat
  for hc: {Nat.is_eq(x, target) == c : Bool}
  for h_neq: {Nat.is_eq(target, other) == False{} : Bool}
  for hih: {M.nat_list_mem(rest1, other) == M.nat_list_mem(rest, other) : Bool}
  {M.nat_list_mem(M.pick_nat_list(c, rest1, x <> rest1), other) == Bool.or(Nat.is_eq(x, other), M.nat_list_mem(rest, other)) : Bool}

def nat_list_remove_mem_other_step(c, x, rest, rest1, target, other, hc, h_neq, hih):
  match c:
    case True{}:
      ex = Arith.nat_eq_to_equal(x, target, hc)
      h_xo_f = Equal.trans(Bool, Nat.is_eq(x, other), Nat.is_eq(target, other), False{},
        cong(Nat, Bool, x, target, v => Nat.is_eq(v, other), ex), h_neq)
      Equal.trans(Bool, M.nat_list_mem(rest1, other), M.nat_list_mem(rest, other), Bool.or(Nat.is_eq(x, other), M.nat_list_mem(rest, other)),
        hih,
        Equal.sym(Bool, Bool.or(Nat.is_eq(x, other), M.nat_list_mem(rest, other)), M.nat_list_mem(rest, other),
          bool_or_false_l(Nat.is_eq(x, other), M.nat_list_mem(rest, other), h_xo_f)))
    case False{}:
      cong(Bool, Bool, M.nat_list_mem(rest1, other), M.nat_list_mem(rest, other), b => Bool.or(Nat.is_eq(x, other), b), hih)

law nat_list_remove_mem_other:
  for +cs: List<&2, Nat>
  for +target: Nat
  for +other: Nat
  for h_neq: {Nat.is_eq(target, other) == False{} : Bool}
  {M.nat_list_mem(M.nat_list_remove(cs, target), other) == M.nat_list_mem(cs, other) : Bool}

def nat_list_remove_mem_other(cs, target, other, h_neq):
  match cs:
    case Nil{}:
      {==}
    case +x <> +rest:
      dup_k(Bool, Nat.is_eq(target, other), False{},
        {M.nat_list_mem(M.nat_list_remove(x <> rest, target), other) == M.nat_list_mem(x <> rest, other) : Bool},
        h_neq,
        hn1 => hn2 =>
          nat_list_remove_mem_other_step(Nat.is_eq(x, target), x, rest, M.nat_list_remove(rest, target), target, other, {==}, hn1, nat_list_remove_mem_other(rest, target, other, hn2)))

law drop_on_rejected_proof:
  for +cs: List<&2, Nat>
  for +idx: Nat
  for +err: M.VerifyErr
  for +peer: Nat
  for +other: Nat
  for h_fail: {M.verify_err_eq(err, M.VOk{}) == False{} : Bool}
  {M.nat_list_mem(M.drop_on_batch_rejected(cs, M.VRes{idx, err}, peer), peer) == False{} : Bool}
  & ({Nat.is_eq(peer, other) == False{} : Bool}
     -> {M.nat_list_mem(M.drop_on_batch_rejected(cs, M.VRes{idx, err}, peer), other)
         == M.nat_list_mem(cs, other) : Bool})

def drop_on_rejected_proof(cs, idx, err, peer, other, h_fail):
  match err:
    case M.VOk{}:
      Arith.absurd(
        {M.nat_list_mem(cs, peer) == False{} : Bool}
        & ({Nat.is_eq(peer, other) == False{} : Bool} -> {M.nat_list_mem(cs, other) == M.nat_list_mem(cs, other) : Bool}),
        Arith.bool_true_ne_false(h_fail))
    case M.VErrContext{}:
      (nat_list_remove_mem_self(cs, peer), h_neq => nat_list_remove_mem_other(cs, peer, other, h_neq))
    case M.VErrHash{}:
      (nat_list_remove_mem_self(cs, peer), h_neq => nat_list_remove_mem_other(cs, peer, other, h_neq))
    case M.VErrSig{}:
      (nat_list_remove_mem_self(cs, peer), h_neq => nat_list_remove_mem_other(cs, peer, other, h_neq))
    case M.VErrPoW{}:
      (nat_list_remove_mem_self(cs, peer), h_neq => nat_list_remove_mem_other(cs, peer, other, h_neq))
    case M.VErrState{}:
      (nat_list_remove_mem_self(cs, peer), h_neq => nat_list_remove_mem_other(cs, peer, other, h_neq))

law nat_list_remove_idem_step:
  for c: Bool
  for +x: Nat
  for +rest1: List<&2, Nat>
  for +target: Nat
  for hc: {Nat.is_eq(x, target) == c : Bool}
  for hih: {M.nat_list_remove(rest1, target) == rest1 : List<&2, Nat>}
  {M.nat_list_remove(M.pick_nat_list(c, rest1, x <> rest1), target) == M.pick_nat_list(c, rest1, x <> rest1) : List<&2, Nat>}

def nat_list_remove_idem_step(c, x, rest1, target, hc, hih):
  match c:
    case True{}:
      hih
    case False{}:
      e1 = cong(Bool, List<&2, Nat>, Nat.is_eq(x, target), False{}, b => M.pick_nat_list(b, M.nat_list_remove(rest1, target), x <> M.nat_list_remove(rest1, target)), hc)
      e2 = cong(List<&2, Nat>, List<&2, Nat>, M.nat_list_remove(rest1, target), rest1, r => x <> r, hih)
      Equal.trans(List<&2, Nat>,
        M.pick_nat_list(Nat.is_eq(x, target), M.nat_list_remove(rest1, target), x <> M.nat_list_remove(rest1, target)),
        x <> M.nat_list_remove(rest1, target),
        x <> rest1,
        e1, e2)

law nat_list_remove_idem:
  for +cs: List<&2, Nat>
  for +target: Nat
  {M.nat_list_remove(M.nat_list_remove(cs, target), target) == M.nat_list_remove(cs, target) : List<&2, Nat>}

def nat_list_remove_idem(cs, target):
  match cs:
    case Nil{}:
      {==}
    case +x <> +rest:
      nat_list_remove_idem_step(Nat.is_eq(x, target), x, M.nat_list_remove(rest, target), target, {==}, nat_list_remove_idem(rest, target))

# Law 5
def Laws.peer_penalty_attribution_spec(qs, cs, peer, other, sc, idx, err):
  p_q_self = cong(Bool, Bool, Nat.is_eq(peer, peer), True{}, b => Bool.or(b, M.nat_list_mem(qs, peer)), Arith.nat_eq_refl(peer))
  (p_q_self,
   (h_neq => bool_or_false_l(Nat.is_eq(peer, other), M.nat_list_mem(qs, other), h_neq),
    (h_fail => drop_on_rejected_proof(cs, idx, err, peer, other, h_fail),
     ({==},
      ({==},
       ({==},
        ({==},
         (bool_or_idem(Nat.is_eq(peer, other), M.nat_list_mem(qs, other)),
          nat_list_remove_idem(cs, peer)))))))))
