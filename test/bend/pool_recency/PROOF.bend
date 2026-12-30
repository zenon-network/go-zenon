import Base
import ../common/arith.bend as Arith
import ./model.bend as M
import ./LAWS.bend as Laws

# Constructive proofs for all 8 consolidated Phase 2B laws in test/bend/pool_recency/LAWS.bend.
# Zero @unsafe, zero ?TODO, zero mutual recursion, strict left-to-right structural termination.

# =============================================================================
# Section 0: Shared Proof Combinators & Core Nat/Bool/Cmp Lemmas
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

law or_true_k:
  for a: Bool
  for b: Bool
  for -R: Type
  for h: {Bool.or(a, b) == True{} : Bool}
  ({a == True{} : Bool} -> R) -> ({b == True{} : Bool} -> R) -> R

def or_true_k(a, b, R, h):
  match a:
    case True{}:
      k1 => k2 => k1({==})
    case False{}:
      k1 => k2 => k2(h)

def sym_t(-a: Bool, e: {a == True{} : Bool}) -> {True{} == a : Bool}:
  Equal.sym(Bool, a, True{}, e)

def sym_f(-a: Bool, e: {a == False{} : Bool}) -> {False{} == a : Bool}:
  Equal.sym(Bool, a, False{}, e)

def cong(-A: Type, -B: Type, -a: A, -b: A, -f: A -> B, e: {a == b : A}) -> {f(a) == f(b) : B}:
  %e : {f(a) == f(_) : B}
  {==}

law bool_or_intro_l:
  for a: Bool
  for b: Bool
  for ha: {a == True{} : Bool}
  {Bool.or(a, b) == True{} : Bool}

def bool_or_intro_l(a, b, ha):
  match a:
    case True{}:
      {==}
    case False{}:
      Arith.absurd({Bool.or(False{}, b) == True{} : Bool}, Arith.bool_false_ne_true(ha))

law bool_or_intro_r:
  for a: Bool
  for b: Bool
  for hb: {b == True{} : Bool}
  {Bool.or(a, b) == True{} : Bool}

def bool_or_intro_r(a, b, hb):
  match a:
    case True{}:
      {==}
    case False{}:
      hb

law bool_or_false_intro:
  for a: Bool
  for b: Bool
  for ha: {a == False{} : Bool}
  for hb: {b == False{} : Bool}
  {Bool.or(a, b) == False{} : Bool}

def bool_or_false_intro(a, b, ha, hb):
  match a:
    case True{}:
      Arith.absurd({Bool.or(True{}, b) == False{} : Bool}, Arith.bool_true_ne_false(ha))
    case False{}:
      hb

law nat_eq_sym:
  for a: Nat
  for b: Nat
  {Nat.is_eq(a, b) == Nat.is_eq(b, a) : Bool}

def nat_eq_sym(a, b):
  match a b:
    case 0n 0n:
      {==}
    case 0n 1n+_:
      {==}
    case 1n+_ 0n:
      {==}
    case 1n+ap 1n+bp:
      nat_eq_sym(ap, bp)

law nat_eq_false_of_lt:
  for a: Nat
  for b: Nat
  for h: {Nat.is_lt(a, b) == True{} : Bool}
  {Nat.is_eq(a, b) == False{} : Bool}

def nat_eq_false_of_lt(a, b, h):
  match a b:
    case 0n 0n:
      Arith.absurd({Nat.is_eq(0n, 0n) == False{} : Bool}, Arith.bool_false_ne_true(h))
    case 0n 1n+_:
      {==}
    case 1n+_ 0n:
      {==}
    case 1n+ap 1n+bp:
      nat_eq_false_of_lt(ap, bp, h)

law nat_eq_false_of_gt:
  for +a: Nat
  for +b: Nat
  for h: {Nat.is_lt(b, a) == True{} : Bool}
  {Nat.is_eq(a, b) == False{} : Bool}

def nat_eq_false_of_gt(a, b, h):
  Equal.trans(Bool, Nat.is_eq(a, b), Nat.is_eq(b, a), False{}, nat_eq_sym(a, b), nat_eq_false_of_lt(b, a, h))

law nat_lt_trans:
  for +a: Nat
  for +b: Nat
  for +c: Nat
  for h1: {Nat.is_lt(a, b) == True{} : Bool}
  for h2: {Nat.is_lt(b, c) == True{} : Bool}
  {Nat.is_lt(a, c) == True{} : Bool}

def nat_lt_trans(a, b, c, h1, h2):
  Arith.nat_lt_trans_le(a, b, c, h1, Arith.nat_lt_implies_le(b, c, h2))

law nat_max_ge_l:
  for +a: Nat
  for +b: Nat
  {Nat.is_le(a, M.nat_max(a, b)) == True{} : Bool}

def nat_max_ge_l_step(le: Bool, +a: Nat, +b: Nat, e: {Nat.is_le(a, b) == le : Bool}) -> {Nat.is_le(a, M.nat_max_step(le, a, b)) == True{} : Bool}:
  match le:
    case True{}:
      e
    case False{}:
      Arith.nat_le_refl(a)

def nat_max_ge_l(a, b):
  nat_max_ge_l_step(Nat.is_le(a, b), a, b, {==})

law nat_max_ge_r:
  for +a: Nat
  for +b: Nat
  {Nat.is_le(b, M.nat_max(a, b)) == True{} : Bool}

def nat_max_ge_r_step(le: Bool, +a: Nat, +b: Nat, e: {Nat.is_le(a, b) == le : Bool}) -> {Nat.is_le(b, M.nat_max_step(le, a, b)) == True{} : Bool}:
  match le:
    case True{}:
      Arith.nat_le_refl(b)
    case False{}:
      Arith.nat_lt_implies_le(b, a, Arith.nat_le_false_implies_lt(a, b, e))

def nat_max_ge_r(a, b):
  nat_max_ge_r_step(Nat.is_le(a, b), a, b, {==})

law nat_add_lt_compat_l:
  for k: Nat
  for a: Nat
  for b: Nat
  for h: {Nat.is_lt(a, b) == True{} : Bool}
  {Nat.is_lt(Nat.add(k, a), Nat.add(k, b)) == True{} : Bool}

def nat_add_lt_compat_l(k, a, b, h):
  match k:
    case 0n:
      h
    case 1n+kp:
      nat_add_lt_compat_l(kp, a, b, h)

law nat_add_lt_cancel_l:
  for k: Nat
  for a: Nat
  for b: Nat
  for h: {Nat.is_lt(Nat.add(k, a), Nat.add(k, b)) == True{} : Bool}
  {Nat.is_lt(a, b) == True{} : Bool}

def nat_add_lt_cancel_l(k, a, b, h):
  match k:
    case 0n:
      h
    case 1n+kp:
      nat_add_lt_cancel_l(kp, a, b, h)

law nat_mul_lt_compat_pos_r:
  for +a: Nat
  for +b: Nat
  for +kp: Nat
  for h: {Nat.is_lt(a, b) == True{} : Bool}
  {Nat.is_lt(Nat.mul(a, 1n+kp), Nat.mul(b, 1n+kp)) == True{} : Bool}

def nat_mul_lt_compat_pos_r(a, b, kp, h):
  match a b:
    case 0n 0n:
      Arith.absurd({Nat.is_lt(0n, 0n) == True{} : Bool}, Arith.bool_false_ne_true(h))
    case 0n 1n+bp:
      {==}
    case 1n+ap 0n:
      Arith.absurd({Nat.is_lt(Nat.mul(1n+ap, 1n+kp), 0n) == True{} : Bool}, Arith.bool_false_ne_true(h))
    case 1n+ap 1n+bp:
      nat_add_lt_compat_l(1n+kp, Nat.mul(ap, 1n+kp), Nat.mul(bp, 1n+kp), nat_mul_lt_compat_pos_r(ap, bp, kp, h))

law nat_mul_lt_cancel_pos_r:
  for +a: Nat
  for +b: Nat
  for +kp: Nat
  for h: {Nat.is_lt(Nat.mul(a, 1n+kp), Nat.mul(b, 1n+kp)) == True{} : Bool}
  {Nat.is_lt(a, b) == True{} : Bool}

def nat_mul_lt_cancel_pos_r(a, b, kp, h):
  match a b:
    case 0n 0n:
      h
    case 0n 1n+bp:
      {==}
    case 1n+ap 0n:
      Arith.absurd({Nat.is_lt(1n+ap, 0n) == True{} : Bool}, Arith.bool_false_ne_true(h))
    case 1n+ap 1n+bp:
      nat_mul_lt_cancel_pos_r(ap, bp, kp, nat_add_lt_cancel_l(1n+kp, Nat.mul(ap, 1n+kp), Nat.mul(bp, 1n+kp), h))

law nat_mul_eq_cancel_pos_r:
  for +a: Nat
  for +b: Nat
  for +kp: Nat
  for e: {Nat.mul(a, 1n+kp) == Nat.mul(b, 1n+kp) : Nat}
  {a == b : Nat}

def nat_mul_eq_cancel_pos_r(a, b, kp, e):
  match a b:
    case 0n 0n:
      {==}
    case 0n 1n+bp:
      Arith.absurd({0n == 1n+bp : Nat}, Arith.nat_zero_ne_succ(Nat.add(kp, Nat.mul(bp, 1n+kp)), e))
    case 1n+ap 0n:
      Arith.absurd({1n+ap == 0n : Nat}, Arith.nat_succ_ne_zero(Nat.add(kp, Nat.mul(ap, 1n+kp)), e))
    case 1n+ap 1n+bp:
      cong(Nat, Nat, ap, bp, x => 1n+x,
        nat_mul_eq_cancel_pos_r(ap, bp, kp,
          Arith.add_cancel_l(1n+kp, Nat.mul(ap, 1n+kp), Nat.mul(bp, 1n+kp), e)))

law mul_swap_mid:
  for +x: Nat
  for +y: Nat
  for +z: Nat
  {Nat.mul(Nat.mul(x, y), z) == Nat.mul(Nat.mul(x, z), y) : Nat}

def mul_swap_mid(x, y, z):
  e1 = Arith.mul_assoc(x, y, z)
  e2 = cong(Nat, Nat, Nat.mul(y, z), Nat.mul(z, y), v => Nat.mul(x, v), Arith.mul_comm(y, z))
  e3 = Equal.sym(Nat, Nat.mul(Nat.mul(x, z), y), Nat.mul(x, Nat.mul(z, y)), Arith.mul_assoc(x, z, y))
  Equal.trans(Nat, Nat.mul(Nat.mul(x, y), z), Nat.mul(x, Nat.mul(z, y)), Nat.mul(Nat.mul(x, z), y),
    Equal.trans(Nat, Nat.mul(Nat.mul(x, y), z), Nat.mul(x, Nat.mul(y, z)), Nat.mul(x, Nat.mul(z, y)), e1, e2),
    e3)

def cmp_disc(c: Cmp) -> Type:
  match c:
    case LT{}:
      Unit
    case EQ{}:
      Empty
    case GT{}:
      Empty

def cmp_disc_gt(c: Cmp) -> Type:
  match c:
    case LT{}:
      Empty
    case EQ{}:
      Empty
    case GT{}:
      Unit

law cmp_lt_ne_eq:
  for e: {LT{} == EQ{} : Cmp}
  Empty

def cmp_lt_ne_eq(e):
  %e : cmp_disc(_)
  Unit{}

law cmp_lt_ne_gt:
  for e: {LT{} == GT{} : Cmp}
  Empty

def cmp_lt_ne_gt(e):
  %e : cmp_disc(_)
  Unit{}

law cmp_gt_ne_eq:
  for e: {GT{} == EQ{} : Cmp}
  Empty

def cmp_gt_ne_eq(e):
  %e : cmp_disc_gt(_)
  Unit{}

law cmp_eq_to_equal:
  for a: Nat
  for b: Nat
  for h: {Nat.cmp(a, b) == EQ{} : Cmp}
  {a == b : Nat}

def cmp_eq_to_equal(a, b, h):
  match a b:
    case 0n 0n:
      {==}
    case 0n 1n+bp:
      Arith.absurd({0n == 1n+bp : Nat}, cmp_lt_ne_eq(h))
    case 1n+ap 0n:
      Arith.absurd({1n+ap == 0n : Nat}, cmp_gt_ne_eq(h))
    case 1n+ap 1n+bp:
      cong(Nat, Nat, ap, bp, x => 1n+x, cmp_eq_to_equal(ap, bp, h))

law cmp_gt_to_lt:
  for a: Nat
  for b: Nat
  for h: {Nat.cmp(a, b) == GT{} : Cmp}
  {Nat.is_lt(b, a) == True{} : Bool}

def cmp_gt_to_lt(a, b, h):
  match a b:
    case 0n 0n:
      Arith.absurd({False{} == True{} : Bool}, cmp_gt_ne_eq(Equal.sym(Cmp, EQ{}, GT{}, h)))
    case 0n 1n+bp:
      Arith.absurd({False{} == True{} : Bool}, cmp_lt_ne_gt(h))
    case 1n+ap 0n:
      {==}
    case 1n+ap 1n+bp:
      cmp_gt_to_lt(ap, bp, h)

law lt_to_cmp_gt:
  for a: Nat
  for b: Nat
  for h: {Nat.is_lt(b, a) == True{} : Bool}
  {Nat.cmp(a, b) == GT{} : Cmp}

def lt_to_cmp_gt(a, b, h):
  match a b:
    case 0n 0n:
      Arith.absurd({EQ{} == GT{} : Cmp}, Arith.bool_false_ne_true(h))
    case 0n 1n+bp:
      Arith.absurd({LT{} == GT{} : Cmp}, Arith.bool_false_ne_true(h))
    case 1n+ap 0n:
      {==}
    case 1n+ap 1n+bp:
      lt_to_cmp_gt(ap, bp, h)

law lt_to_cmp_lt:
  for a: Nat
  for b: Nat
  for h: {Nat.is_lt(a, b) == True{} : Bool}
  {Nat.cmp(a, b) == LT{} : Cmp}

def lt_to_cmp_lt(a, b, h):
  match a b:
    case 0n 0n:
      Arith.absurd({EQ{} == LT{} : Cmp}, Arith.bool_false_ne_true(h))
    case 0n 1n+bp:
      {==}
    case 1n+ap 0n:
      Arith.absurd({GT{} == LT{} : Cmp}, Arith.bool_false_ne_true(h))
    case 1n+ap 1n+bp:
      lt_to_cmp_lt(ap, bp, h)

law gt_to_cmp_gt:
  for a: Nat
  for b: Nat
  for h: {Nat.is_gt(a, b) == True{} : Bool}
  {Nat.cmp(a, b) == GT{} : Cmp}

def gt_to_cmp_gt(a, b, h):
  match a b:
    case 0n 0n:
      Arith.absurd({EQ{} == GT{} : Cmp}, Arith.bool_false_ne_true(h))
    case 0n 1n+bp:
      Arith.absurd({LT{} == GT{} : Cmp}, Arith.bool_false_ne_true(h))
    case 1n+ap 0n:
      {==}
    case 1n+ap 1n+bp:
      gt_to_cmp_gt(ap, bp, h)

law equal_to_cmp_eq:
  for +a: Nat
  for +b: Nat
  for e: {a == b : Nat}
  {Nat.cmp(a, b) == EQ{} : Cmp}

def equal_to_cmp_eq(a, b, e):
  Equal.trans(Cmp, Nat.cmp(a, b), Nat.cmp(b, b), EQ{},
    cong(Nat, Cmp, a, b, x => Nat.cmp(x, b), e),
    Arith.cmp_refl(b))

# =============================================================================
# Section 1: Subsystem 1 — Mailbox & Embedded FIFO Sequencer (Laws 1-2)
# =============================================================================

law ac_get_set_same:
  for xs: List<&2, M.AddrCount>
  for +a: Nat
  for c: Nat
  {M.ac_get(M.ac_set(xs, a, c), a) == c : Nat}

def ac_get_set_same(xs, a, c):
  %sym_t(Nat.is_eq(a, a), Arith.nat_eq_refl(a)) : {M.pick_nat(_, c, M.ac_get(xs, a)) == c : Nat}
  {==}

law ac_get_set_other:
  for xs: List<&2, M.AddrCount>
  for +a1: Nat
  for +a2: Nat
  for c: Nat
  for hne: {Nat.is_eq(a1, a2) == False{} : Bool}
  {M.ac_get(M.ac_set(xs, a1, c), a2) == M.ac_get(xs, a2) : Nat}

def ac_get_set_other(xs, a1, a2, c, hne):
  %sym_f(Nat.is_eq(a1, a2), hne) : {M.pick_nat(_, c, M.ac_get(xs, a2)) == M.ac_get(xs, a2) : Nat}
  {==}

law ss_get_set_same:
  for xs: List<&2, M.SeqSlot>
  for +a: Nat
  for +idx: Nat
  for sh: Nat
  {M.ss_get(M.ss_set(xs, a, idx, sh), a, idx) == Some{sh} : Maybe<&2, Nat>}

def ss_get_set_same(xs, a, idx, sh):
  h = Arith.bool_and_intro(Nat.is_eq(a, a), Nat.is_eq(idx, idx), Arith.nat_eq_refl(a), Arith.nat_eq_refl(idx))
  %sym_t(Bool.and(Nat.is_eq(a, a), Nat.is_eq(idx, idx)), h) : {M.pick_maybe_nat(_, sh, M.ss_get(xs, a, idx)) == Some{sh} : Maybe<&2, Nat>}
  {==}

law ss_get_set_other_idx:
  for xs: List<&2, M.SeqSlot>
  for +a: Nat
  for +i1: Nat
  for +i2: Nat
  for sh: Nat
  for hne: {Nat.is_eq(i1, i2) == False{} : Bool}
  {M.ss_get(M.ss_set(xs, a, i1, sh), a, i2) == M.ss_get(xs, a, i2) : Maybe<&2, Nat>}

def ss_get_set_other_idx(xs, a, i1, i2, sh, hne):
  h = Arith.nat_eq_refl(a)
  hf = Equal.trans(Bool, Bool.and(Nat.is_eq(a, a), Nat.is_eq(i1, i2)), Nat.is_eq(i1, i2), False{},
         cong(Bool, Bool, Nat.is_eq(a, a), True{}, x => Bool.and(x, Nat.is_eq(i1, i2)), h), hne)
  %sym_f(Bool.and(Nat.is_eq(a, a), Nat.is_eq(i1, i2)), hf) : {M.pick_maybe_nat(_, sh, M.ss_get(xs, a, i2)) == M.ss_get(xs, a, i2) : Maybe<&2, Nat>}
  {==}

# Law 1 helpers: enqueue_embedded_sends properties
law confirm_send_emb_num:
  for ms: M.MailboxState
  for +addr: Nat
  for h: Nat
  {M.mbox_num_inserted(M.confirm_send(ms, addr, h, True{}), addr) == 1n+M.mbox_num_inserted(ms, addr) : Nat}

def confirm_send_emb_num(ms, addr, h):
  match ms:
    case M.MBox{_, _, _, +nums, _, _}:
      ac_get_set_same(nums, addr, 1n+M.ac_get(nums, addr))

law confirm_send_emb_cursor:
  for ms: M.MailboxState
  for +addr: Nat
  for h: Nat
  {M.mbox_seq_cursor(M.confirm_send(ms, addr, h, True{}), addr) == M.mbox_seq_cursor(ms, addr) : Nat}

def confirm_send_emb_cursor(ms, addr, h):
  match ms:
    case M.MBox{_, _, _, _, _, _}:
      {==}

law confirm_send_commutes_set_cursor:
  for ms: M.MailboxState
  for +addr: Nat
  for h: Nat
  for c: Nat
  {M.confirm_send(M.mbox_set_cursor(ms, addr, c), addr, h, True{}) ==
   M.mbox_set_cursor(M.confirm_send(ms, addr, h, True{}), addr, c) : M.MailboxState}

def confirm_send_commutes_set_cursor(ms, addr, h, c):
  match ms:
    case M.MBox{_, _, _, _, _, _}:
      {==}

law enqueue_commutes_set_cursor:
  for hs: List<&2, Nat>
  for +ms: M.MailboxState
  for +addr: Nat
  for +c: Nat
  {M.enqueue_embedded_sends(hs, M.mbox_set_cursor(ms, addr, c), addr) ==
   M.mbox_set_cursor(M.enqueue_embedded_sends(hs, ms, addr), addr, c) : M.MailboxState}

def enqueue_commutes_set_cursor(hs, ms, addr, c):
  match hs:
    case Nil{}:
      {==}
    case +h <> +rest:
      e1 = cong(M.MailboxState, M.MailboxState,
        M.confirm_send(M.mbox_set_cursor(ms, addr, c), addr, h, True{}),
        M.mbox_set_cursor(M.confirm_send(ms, addr, h, True{}), addr, c),
        s => M.enqueue_embedded_sends(rest, s, addr),
        confirm_send_commutes_set_cursor(ms, addr, h, c))
      e2 = enqueue_commutes_set_cursor(rest, M.confirm_send(ms, addr, h, True{}), addr, c)
      Equal.trans(M.MailboxState,
        M.enqueue_embedded_sends(rest, M.confirm_send(M.mbox_set_cursor(ms, addr, c), addr, h, True{}), addr),
        M.enqueue_embedded_sends(rest, M.mbox_set_cursor(M.confirm_send(ms, addr, h, True{}), addr, c), addr),
        M.mbox_set_cursor(M.enqueue_embedded_sends(rest, M.confirm_send(ms, addr, h, True{}), addr), addr, c),
        e1, e2)

law enqueue_num_inserted:
  for hs: List<&2, Nat>
  for +ms: M.MailboxState
  for +addr: Nat
  {M.mbox_num_inserted(M.enqueue_embedded_sends(hs, ms, addr), addr) ==
   Nat.add(M.mbox_num_inserted(ms, addr), List.length(&2, Nat, hs)) : Nat}

def enqueue_num_inserted(hs, ms, addr):
  match hs:
    case Nil{}:
      Equal.sym(Nat, Nat.add(M.mbox_num_inserted(ms, addr), 0n), M.mbox_num_inserted(ms, addr),
        Arith.add_zero_r(M.mbox_num_inserted(ms, addr)))
    case +h <> +rest:
      +ms1 = M.confirm_send(ms, addr, h, True{})
      e1 = enqueue_num_inserted(rest, ms1, addr)
      e2 = cong(Nat, Nat, M.mbox_num_inserted(ms1, addr), 1n+M.mbox_num_inserted(ms, addr),
             x => Nat.add(x, List.length(&2, Nat, rest)), confirm_send_emb_num(ms, addr, h))
      e3 = Equal.sym(Nat,
             Nat.add(M.mbox_num_inserted(ms, addr), 1n+List.length(&2, Nat, rest)),
             1n+Nat.add(M.mbox_num_inserted(ms, addr), List.length(&2, Nat, rest)),
             Arith.add_succ_r(M.mbox_num_inserted(ms, addr), List.length(&2, Nat, rest)))
      Equal.trans(Nat,
        M.mbox_num_inserted(M.enqueue_embedded_sends(rest, ms1, addr), addr),
        1n+Nat.add(M.mbox_num_inserted(ms, addr), List.length(&2, Nat, rest)),
        Nat.add(M.mbox_num_inserted(ms, addr), 1n+List.length(&2, Nat, rest)),
        Equal.trans(Nat,
          M.mbox_num_inserted(M.enqueue_embedded_sends(rest, ms1, addr), addr),
          Nat.add(M.mbox_num_inserted(ms1, addr), List.length(&2, Nat, rest)),
          1n+Nat.add(M.mbox_num_inserted(ms, addr), List.length(&2, Nat, rest)),
          e1, e2),
        e3)

law enqueue_preserves_cursor:
  for hs: List<&2, Nat>
  for +ms: M.MailboxState
  for +addr: Nat
  {M.mbox_seq_cursor(M.enqueue_embedded_sends(hs, ms, addr), addr) == M.mbox_seq_cursor(ms, addr) : Nat}

def enqueue_preserves_cursor(hs, ms, addr):
  match hs:
    case Nil{}:
      {==}
    case +h <> rest:
      Equal.trans(Nat,
        M.mbox_seq_cursor(M.enqueue_embedded_sends(rest, M.confirm_send(ms, addr, h, True{}), addr), addr),
        M.mbox_seq_cursor(M.confirm_send(ms, addr, h, True{}), addr),
        M.mbox_seq_cursor(ms, addr),
        enqueue_preserves_cursor(rest, M.confirm_send(ms, addr, h, True{}), addr),
        confirm_send_emb_cursor(ms, addr, h))

def mbox_slot_get(ms: M.MailboxState, addr: Nat, idx: Nat) -> Maybe<&2, Nat>:
  match ms:
    case M.MBox{_, _, _, _, entries, _}:
      M.ss_get(entries, addr, idx)

law confirm_send_preserves_slot_lt:
  for ms: M.MailboxState
  for +addr: Nat
  for h: Nat
  for +idx: Nat
  for hlt: {Nat.is_lt(idx, M.mbox_num_inserted(ms, addr)) == True{} : Bool}
  {mbox_slot_get(M.confirm_send(ms, addr, h, True{}), addr, idx) == mbox_slot_get(ms, addr, idx) : Maybe<&2, Nat>}

def confirm_send_preserves_slot_lt(ms, addr, h, idx, hlt):
  match ms:
    case M.MBox{_, _, _, +nums, entries, _}:
      ss_get_set_other_idx(entries, addr, M.ac_get(nums, addr), idx, h,
        nat_eq_false_of_gt(M.ac_get(nums, addr), idx, hlt))

law enqueue_preserves_slot_lt:
  for hs: List<&2, Nat>
  for +ms: M.MailboxState
  for +addr: Nat
  for +idx: Nat
  for hlt: {Nat.is_lt(idx, M.mbox_num_inserted(ms, addr)) == True{} : Bool}
  {mbox_slot_get(M.enqueue_embedded_sends(hs, ms, addr), addr, idx) == mbox_slot_get(ms, addr, idx) : Maybe<&2, Nat>}

def enqueue_preserves_slot_lt(hs, ms, addr, idx, hlt):
  match hs:
    case Nil{}:
      {==}
    case +h <> +rest:
      +ms1 = M.confirm_send(ms, addr, h, True{})
      dup_k(Bool, Nat.is_lt(idx, M.mbox_num_inserted(ms, addr)), True{},
        {mbox_slot_get(M.enqueue_embedded_sends(rest, ms1, addr), addr, idx) == mbox_slot_get(ms, addr, idx) : Maybe<&2, Nat>},
        hlt)(hl1 => hl2 =>
          h_lt1 = Equal.trans(Bool,
            Nat.is_lt(idx, M.mbox_num_inserted(ms1, addr)),
            Nat.is_lt(idx, 1n+M.mbox_num_inserted(ms, addr)),
            True{},
            cong(Nat, Bool, M.mbox_num_inserted(ms1, addr), 1n+M.mbox_num_inserted(ms, addr),
              x => Nat.is_lt(idx, x), confirm_send_emb_num(ms, addr, h)),
            nat_lt_trans(idx, M.mbox_num_inserted(ms, addr), 1n+M.mbox_num_inserted(ms, addr),
              hl1, Arith.nat_lt_succ_self(M.mbox_num_inserted(ms, addr))))
          Equal.trans(Maybe<&2, Nat>,
            mbox_slot_get(M.enqueue_embedded_sends(rest, ms1, addr), addr, idx),
            mbox_slot_get(ms1, addr, idx),
            mbox_slot_get(ms, addr, idx),
            enqueue_preserves_slot_lt(rest, ms1, addr, idx, h_lt1),
            confirm_send_preserves_slot_lt(ms, addr, h, idx, hl2)))

law sequencer_front_eq_slot:
  for +ms: M.MailboxState
  for +addr: Nat
  for hlt: {Nat.is_lt(M.mbox_seq_cursor(ms, addr), M.mbox_num_inserted(ms, addr)) == True{} : Bool}
  {M.sequencer_front(ms, addr) == mbox_slot_get(ms, addr, M.mbox_seq_cursor(ms, addr)) : Maybe<&2, Nat>}

def sequencer_front_eq_slot(ms, addr, hlt):
  match ms:
    case M.MBox{_, _, _, +nums, entries, +curs}:
      %sym_t(Nat.is_lt(M.ac_get(curs, addr), M.ac_get(nums, addr)), hlt) :
        {M.sequencer_front_go(_, entries, addr, M.ac_get(curs, addr), M.ac_get(nums, addr)) == M.ss_get(entries, addr, M.ac_get(curs, addr)) : Maybe<&2, Nat>}
      {==}

law sequencer_pop_eq_set_cursor:
  for +ms: M.MailboxState
  for +addr: Nat
  for hlt: {Nat.is_lt(M.mbox_seq_cursor(ms, addr), M.mbox_num_inserted(ms, addr)) == True{} : Bool}
  {M.sequencer_pop(ms, addr) == M.mbox_set_cursor(ms, addr, 1n+M.mbox_seq_cursor(ms, addr)) : M.MailboxState}

def sequencer_pop_eq_set_cursor(ms, addr, hlt):
  match ms:
    case M.MBox{unrec, pend, rhs, +nums, entries, +curs}:
      %sym_t(Nat.is_lt(M.ac_get(curs, addr), M.ac_get(nums, addr)), hlt) :
        {M.sequencer_pop_go(_, unrec, pend, rhs, nums, entries, curs, addr, M.ac_get(curs, addr)) ==
         M.MBox{unrec, pend, rhs, nums, entries, M.ac_set(curs, addr, 1n+M.ac_get(curs, addr))} : M.MailboxState}
      {==}

law confirm_send_slot_self:
  for ms: M.MailboxState
  for +addr: Nat
  for h: Nat
  {mbox_slot_get(M.confirm_send(ms, addr, h, True{}), addr, M.mbox_num_inserted(ms, addr)) == Some{h} : Maybe<&2, Nat>}

def confirm_send_slot_self(ms, addr, h):
  match ms:
    case M.MBox{_, _, _, +nums, entries, _}:
      ss_get_set_same(entries, addr, M.ac_get(nums, addr), h)

law mbox_set_cursor_get:
  for ms: M.MailboxState
  for +addr: Nat
  for c: Nat
  {M.mbox_seq_cursor(M.mbox_set_cursor(ms, addr, c), addr) == c : Nat}

def mbox_set_cursor_get(ms, addr, c):
  match ms:
    case M.MBox{_, _, _, _, _, curs}:
      ac_get_set_same(curs, addr, c)

law mbox_set_cursor_preserves_num:
  for ms: M.MailboxState
  for +addr: Nat
  for c: Nat
  {M.mbox_num_inserted(M.mbox_set_cursor(ms, addr, c), addr) == M.mbox_num_inserted(ms, addr) : Nat}

def mbox_set_cursor_preserves_num(ms, addr, c):
  match ms:
    case M.MBox{_, _, _, _, _, _}:
      {==}

law drain_after_enqueue_go:
  for hs: List<&2, Nat>
  for +ms: M.MailboxState
  for +addr: Nat
  for hsync: {M.mbox_seq_cursor(ms, addr) == M.mbox_num_inserted(ms, addr) : Nat}
  {M.sequencer_drain_go(List.length(&2, Nat, hs), M.enqueue_embedded_sends(hs, ms, addr), addr) == hs : List<&2, Nat>}

def drain_after_enqueue_go(hs, ms, addr, hsync):
  match hs:
    case Nil{}:
      {==}
    case +h <> +rest:
      +ms1 = M.confirm_send(ms, addr, h, True{})
      +ms2 = M.enqueue_embedded_sends(rest, ms1, addr)
      +k = M.mbox_num_inserted(ms, addr)
      +len_r = List.length(&2, Nat, rest)
      # cur(ms2) == k
      e_cur2_0 = Equal.trans(Nat, M.mbox_seq_cursor(ms2, addr), M.mbox_seq_cursor(ms1, addr), k,
        enqueue_preserves_cursor(rest, ms1, addr),
        Equal.trans(Nat, M.mbox_seq_cursor(ms1, addr), M.mbox_seq_cursor(ms, addr), k,
          confirm_send_emb_cursor(ms, addr, h), hsync))
      dup_k(Nat, M.mbox_seq_cursor(ms2, addr), k,
        {M.sequencer_drain_step(M.sequencer_front(ms2, addr), M.sequencer_drain_go(len_r, M.sequencer_pop(ms2, addr), addr)) == h <> rest : List<&2, Nat>},
        e_cur2_0)(e_cur2_lt => e_cur2 =>
      # num(ms2) == (1+k) + len_r == 1 + (len_r + k)
      e_num1 = confirm_send_emb_num(ms, addr, h)
      e_num2 = Equal.trans(Nat, M.mbox_num_inserted(ms2, addr), Nat.add(M.mbox_num_inserted(ms1, addr), len_r), 1n+Nat.add(len_r, k),
        enqueue_num_inserted(rest, ms1, addr),
        Equal.trans(Nat, Nat.add(M.mbox_num_inserted(ms1, addr), len_r), 1n+Nat.add(k, len_r), 1n+Nat.add(len_r, k),
          cong(Nat, Nat, M.mbox_num_inserted(ms1, addr), 1n+k, x => Nat.add(x, len_r), e_num1),
          cong(Nat, Nat, Nat.add(k, len_r), Nat.add(len_r, k), x => 1n+x, Arith.add_comm(k, len_r))))
      # cur(ms2) < num(ms2)
      h_lt2 = Equal.trans(Bool,
        Nat.is_lt(M.mbox_seq_cursor(ms2, addr), M.mbox_num_inserted(ms2, addr)),
        Nat.is_lt(k, 1n+Nat.add(len_r, k)),
        True{},
        Equal.trans(Bool,
          Nat.is_lt(M.mbox_seq_cursor(ms2, addr), M.mbox_num_inserted(ms2, addr)),
          Nat.is_lt(k, M.mbox_num_inserted(ms2, addr)),
          Nat.is_lt(k, 1n+Nat.add(len_r, k)),
          cong(Nat, Bool, M.mbox_seq_cursor(ms2, addr), k, x => Nat.is_lt(x, M.mbox_num_inserted(ms2, addr)), e_cur2_lt),
          cong(Nat, Bool, M.mbox_num_inserted(ms2, addr), 1n+Nat.add(len_r, k), x => Nat.is_lt(k, x), e_num2)),
        Arith.nat_lt_add_r(k, len_r))
      dup_k(Bool, Nat.is_lt(M.mbox_seq_cursor(ms2, addr), M.mbox_num_inserted(ms2, addr)), True{},
        {M.sequencer_drain_step(M.sequencer_front(ms2, addr), M.sequencer_drain_go(len_r, M.sequencer_pop(ms2, addr), addr)) == h <> rest : List<&2, Nat>},
        h_lt2)(hlt_a => hlt_b =>
          dup_k(Nat, M.mbox_seq_cursor(ms2, addr), k,
            {M.sequencer_drain_step(M.sequencer_front(ms2, addr), M.sequencer_drain_go(len_r, M.sequencer_pop(ms2, addr), addr)) == h <> rest : List<&2, Nat>},
            e_cur2)(ec_a => ec_b =>
              # front(ms2) == Some{h}
              h_k_lt_num1 = Equal.trans(Bool, Nat.is_lt(k, M.mbox_num_inserted(ms1, addr)), Nat.is_lt(k, 1n+k), True{},
                cong(Nat, Bool, M.mbox_num_inserted(ms1, addr), 1n+k, x => Nat.is_lt(k, x), confirm_send_emb_num(ms, addr, h)),
                Arith.nat_lt_succ_self(k))
              e_slot1 = confirm_send_slot_self(ms, addr, h)
              e_front = Equal.trans(Maybe<&2, Nat>, M.sequencer_front(ms2, addr), mbox_slot_get(ms2, addr, k), Some{h},
                Equal.trans(Maybe<&2, Nat>, M.sequencer_front(ms2, addr), mbox_slot_get(ms2, addr, M.mbox_seq_cursor(ms2, addr)), mbox_slot_get(ms2, addr, k),
                  sequencer_front_eq_slot(ms2, addr, hlt_a),
                  cong(Nat, Maybe<&2, Nat>, M.mbox_seq_cursor(ms2, addr), k, x => mbox_slot_get(ms2, addr, x), ec_a)),
                Equal.trans(Maybe<&2, Nat>, mbox_slot_get(ms2, addr, k), mbox_slot_get(ms1, addr, k), Some{h},
                  enqueue_preserves_slot_lt(rest, ms1, addr, k, h_k_lt_num1),
                  e_slot1))
              # pop(ms2) == enqueue_embedded_sends(rest, mbox_set_cursor(ms1, addr, 1n+k), addr)
              +ms1_pop = M.mbox_set_cursor(ms1, addr, 1n+k)
              e_pop = Equal.trans(M.MailboxState, M.sequencer_pop(ms2, addr), M.mbox_set_cursor(ms2, addr, 1n+k), M.enqueue_embedded_sends(rest, ms1_pop, addr),
                Equal.trans(M.MailboxState, M.sequencer_pop(ms2, addr), M.mbox_set_cursor(ms2, addr, 1n+M.mbox_seq_cursor(ms2, addr)), M.mbox_set_cursor(ms2, addr, 1n+k),
                  sequencer_pop_eq_set_cursor(ms2, addr, hlt_b),
                  cong(Nat, M.MailboxState, M.mbox_seq_cursor(ms2, addr), k, x => M.mbox_set_cursor(ms2, addr, 1n+x), ec_b)),
                Equal.sym(M.MailboxState, M.enqueue_embedded_sends(rest, ms1_pop, addr), M.mbox_set_cursor(ms2, addr, 1n+k),
                  enqueue_commutes_set_cursor(rest, ms1, addr, 1n+k)))
              # ms1_pop satisfies cursor == num_inserted
              e_num_pop = Equal.trans(Nat, M.mbox_num_inserted(ms1_pop, addr), M.mbox_num_inserted(ms1, addr), 1n+k,
                mbox_set_cursor_preserves_num(ms1, addr, 1n+k),
                confirm_send_emb_num(ms, addr, h))
              e_sync1 = Equal.trans(Nat, M.mbox_seq_cursor(ms1_pop, addr), 1n+k, M.mbox_num_inserted(ms1_pop, addr),
                mbox_set_cursor_get(ms1, addr, 1n+k),
                Equal.sym(Nat, M.mbox_num_inserted(ms1_pop, addr), 1n+k, e_num_pop))
              e_tail = Equal.trans(List<&2, Nat>,
                M.sequencer_drain_go(len_r, M.sequencer_pop(ms2, addr), addr),
                M.sequencer_drain_go(len_r, M.enqueue_embedded_sends(rest, ms1_pop, addr), addr),
                rest,
                cong(M.MailboxState, List<&2, Nat>, M.sequencer_pop(ms2, addr), M.enqueue_embedded_sends(rest, ms1_pop, addr),
                  s => M.sequencer_drain_go(len_r, s, addr), e_pop),
                drain_after_enqueue_go(rest, ms1_pop, addr, e_sync1))
              e_step1 = cong(Maybe<&2, Nat>, List<&2, Nat>, M.sequencer_front(ms2, addr), Some{h},
                mf => M.sequencer_drain_step(mf, M.sequencer_drain_go(len_r, M.sequencer_pop(ms2, addr), addr)), e_front)
              e_step2 = cong(List<&2, Nat>, List<&2, Nat>,
                M.sequencer_drain_go(len_r, M.sequencer_pop(ms2, addr), addr), rest,
                tl => h <> tl, e_tail)
              Equal.trans(List<&2, Nat>,
                M.sequencer_drain_step(M.sequencer_front(ms2, addr), M.sequencer_drain_go(len_r, M.sequencer_pop(ms2, addr), addr)),
                h <> M.sequencer_drain_go(len_r, M.sequencer_pop(ms2, addr), addr),
                h <> rest, e_step1, e_step2))))

law sequencer_fifo_strict_order_pf:
  for +hs: List<&2, Nat>
  for +ms: M.MailboxState
  for +addr: Nat
  for hsync: {M.mbox_seq_cursor(ms, addr) == M.mbox_num_inserted(ms, addr) : Nat}
  {M.sequencer_drain(M.enqueue_embedded_sends(hs, ms, addr), addr) == hs : List<&2, Nat>}

def sequencer_fifo_strict_order_pf(hs, ms, addr, hsync):
  +ms_end = M.enqueue_embedded_sends(hs, ms, addr)
  +k = M.mbox_num_inserted(ms, addr)
  +len_hs = List.length(&2, Nat, hs)
  dup_k(Nat, M.mbox_seq_cursor(ms, addr), k,
    {M.sequencer_drain(ms_end, addr) == hs : List<&2, Nat>}, hsync)(hs1 => hs2 =>
      e_cur = Equal.trans(Nat, M.mbox_seq_cursor(ms_end, addr), M.mbox_seq_cursor(ms, addr), k,
        enqueue_preserves_cursor(hs, ms, addr), hs1)
      e_num = enqueue_num_inserted(hs, ms, addr)
      e_sub = Equal.trans(Nat,
        Nat.sub(M.mbox_num_inserted(ms_end, addr), M.mbox_seq_cursor(ms_end, addr)),
        Nat.sub(Nat.add(k, len_hs), k),
        len_hs,
        Equal.trans(Nat,
          Nat.sub(M.mbox_num_inserted(ms_end, addr), M.mbox_seq_cursor(ms_end, addr)),
          Nat.sub(Nat.add(k, len_hs), M.mbox_seq_cursor(ms_end, addr)),
          Nat.sub(Nat.add(k, len_hs), k),
          cong(Nat, Nat, M.mbox_num_inserted(ms_end, addr), Nat.add(k, len_hs),
            x => Nat.sub(x, M.mbox_seq_cursor(ms_end, addr)), e_num),
          cong(Nat, Nat, M.mbox_seq_cursor(ms_end, addr), k,
            x => Nat.sub(Nat.add(k, len_hs), x), e_cur)),
        Arith.add_sub_cancel_l(k, len_hs))
      Equal.trans(List<&2, Nat>,
        M.sequencer_drain_go(Nat.sub(M.mbox_num_inserted(ms_end, addr), M.mbox_seq_cursor(ms_end, addr)), ms_end, addr),
        M.sequencer_drain_go(len_hs, ms_end, addr),
        hs,
        cong(Nat, List<&2, Nat>, Nat.sub(M.mbox_num_inserted(ms_end, addr), M.mbox_seq_cursor(ms_end, addr)), len_hs,
          n => M.sequencer_drain_go(n, ms_end, addr), e_sub),
        drain_after_enqueue_go(hs, ms, addr, hs2)))

# Law 2: sequencer_pop_advances_cursor_by_one
law seq_pop_other_go:
  for has_item: Bool
  for unrec: List<&2, M.AddrHash>
  for pend: List<&2, M.AddrHash>
  for rhs: List<&2, M.RecvHdr>
  for nums: List<&2, M.AddrCount>
  for entries: List<&2, M.SeqSlot>
  for curs: List<&2, M.AddrCount>
  for +addr: Nat
  for +other: Nat
  for cur: Nat
  for hne: {Nat.is_eq(other, addr) == False{} : Bool}
  {M.mbox_seq_cursor(M.sequencer_pop_go(has_item, unrec, pend, rhs, nums, entries, curs, addr, cur), other) ==
   M.ac_get(curs, other) : Nat}

def seq_pop_other_go(has_item, unrec, pend, rhs, nums, entries, curs, addr, other, cur, hne):
  match has_item:
    case False{}:
      {==}
    case True{}:
      ac_get_set_other(curs, addr, other, 1n+cur,
        Equal.trans(Bool, Nat.is_eq(addr, other), Nat.is_eq(other, addr), False{}, nat_eq_sym(addr, other), hne))

law seq_pop_nonempty_ok:
  for unrec: List<&2, M.AddrHash>
  for pend: List<&2, M.AddrHash>
  for rhs: List<&2, M.RecvHdr>
  for +nums: List<&2, M.AddrCount>
  for entries: List<&2, M.SeqSlot>
  for +curs: List<&2, M.AddrCount>
  for +addr: Nat
  for hlt: {Nat.is_lt(M.ac_get(curs, addr), M.ac_get(nums, addr)) == True{} : Bool}
  {M.mbox_seq_cursor(M.sequencer_pop_go(Nat.is_lt(M.ac_get(curs, addr), M.ac_get(nums, addr)), unrec, pend, rhs, nums, entries, curs, addr, M.ac_get(curs, addr)), addr) == 1n+M.ac_get(curs, addr) : Nat}
  & {M.mbox_num_inserted(M.sequencer_pop_go(Nat.is_lt(M.ac_get(curs, addr), M.ac_get(nums, addr)), unrec, pend, rhs, nums, entries, curs, addr, M.ac_get(curs, addr)), addr) == M.ac_get(nums, addr) : Nat}

def seq_pop_nonempty_ok(unrec, pend, rhs, nums, entries, curs, addr, hlt):
  +cur = M.ac_get(curs, addr)
  +num = M.ac_get(nums, addr)
  %sym_t(Nat.is_lt(cur, num), hlt) :
    {M.mbox_seq_cursor(M.sequencer_pop_go(_, unrec, pend, rhs, nums, entries, curs, addr, cur), addr) == 1n+cur : Nat}
    & {M.mbox_num_inserted(M.sequencer_pop_go(_, unrec, pend, rhs, nums, entries, curs, addr, cur), addr) == num : Nat}
  (ac_get_set_same(curs, addr, 1n+cur), {==})

law seq_pop_empty_noop:
  for unrec: List<&2, M.AddrHash>
  for pend: List<&2, M.AddrHash>
  for rhs: List<&2, M.RecvHdr>
  for +nums: List<&2, M.AddrCount>
  for entries: List<&2, M.SeqSlot>
  for +curs: List<&2, M.AddrCount>
  for +addr: Nat
  for hge: {Nat.is_lt(M.ac_get(curs, addr), M.ac_get(nums, addr)) == False{} : Bool}
  {M.sequencer_pop_go(Nat.is_lt(M.ac_get(curs, addr), M.ac_get(nums, addr)), unrec, pend, rhs, nums, entries, curs, addr, M.ac_get(curs, addr)) ==
   M.MBox{unrec, pend, rhs, nums, entries, curs} : M.MailboxState}

def seq_pop_empty_noop(unrec, pend, rhs, nums, entries, curs, addr, hge):
  +cur = M.ac_get(curs, addr)
  +num = M.ac_get(nums, addr)
  %sym_f(Nat.is_lt(cur, num), hge) :
    {M.sequencer_pop_go(_, unrec, pend, rhs, nums, entries, curs, addr, cur) ==
     M.MBox{unrec, pend, rhs, nums, entries, curs} : M.MailboxState}
  {==}

def Laws.sequencer_fifo_spec(hs, ms, addr, other):
  match ms:
    case M.MBox{+unrec, +pend, +rhs, +nums, +entries, +curs}:
      +cur = M.ac_get(curs, addr)
      +num = M.ac_get(nums, addr)
      (hsync => sequencer_fifo_strict_order_pf(hs, M.MBox{unrec, pend, rhs, nums, entries, curs}, addr, hsync),
        (hlt => seq_pop_nonempty_ok(unrec, pend, rhs, nums, entries, curs, addr, hlt),
          (hge => seq_pop_empty_noop(unrec, pend, rhs, nums, entries, curs, addr, hge),
           hne => seq_pop_other_go(Nat.is_lt(cur, num), unrec, pend, rhs, nums, entries, curs, addr, other, cur, hne))))

# Law 3: receive_deletes_pending_keeps_unreceived
law ah_has_remove_self_step:
  for drop: Bool
  for +ea: Nat
  for +eh: Nat
  for +a: Nat
  for +h: Nat
  for rest: List<&2, M.AddrHash>
  for hdrop: {Bool.and(Nat.is_eq(ea, a), Nat.is_eq(eh, h)) == drop : Bool}
  for ih: {M.ah_has(M.ah_remove(rest, a, h), a, h) == False{} : Bool}
  {M.ah_has(M.ah_remove_keep(drop, M.AH{ea, eh}, M.ah_remove(rest, a, h)), a, h) == False{} : Bool}

def ah_has_remove_self_step(drop, ea, eh, a, h, rest, hdrop, ih):
  match drop:
    case True{}:
      ih
    case False{}:
      bool_or_false_intro(Bool.and(Nat.is_eq(ea, a), Nat.is_eq(eh, h)), M.ah_has(M.ah_remove(rest, a, h), a, h), hdrop, ih)

law ah_has_remove_self:
  for xs: List<&2, M.AddrHash>
  for +a: Nat
  for +h: Nat
  {M.ah_has(M.ah_remove(xs, a, h), a, h) == False{} : Bool}

def ah_has_remove_self(xs, a, h):
  match xs:
    case Nil{}:
      {==}
    case M.AH{+ea, +eh} <> +rest:
      ah_has_remove_self_step(Bool.and(Nat.is_eq(ea, a), Nat.is_eq(eh, h)), ea, eh, a, h, rest, {==}, ah_has_remove_self(rest, a, h))

law ah_has_add_self:
  for xs: List<&2, M.AddrHash>
  for +a: Nat
  for +h: Nat
  {M.ah_has(M.ah_add(xs, a, h), a, h) == True{} : Bool}

def ah_has_add_self(xs, a, h):
  bool_or_intro_l(Bool.and(Nat.is_eq(a, a), Nat.is_eq(h, h)), M.ah_has(M.ah_remove(xs, a, h), a, h),
    Arith.bool_and_intro(Nat.is_eq(a, a), Nat.is_eq(h, h), Arith.nat_eq_refl(a), Arith.nat_eq_refl(h)))

law ah_has_remove_other_step:
  for drop: Bool
  for +ea: Nat
  for +eh: Nat
  for +a1: Nat
  for +h1: Nat
  for +a2: Nat
  for +h2: Nat
  for rest: List<&2, M.AddrHash>
  for hne: {Bool.and(Nat.is_eq(a2, a1), Nat.is_eq(h2, h1)) == False{} : Bool}
  for hdrop: {Bool.and(Nat.is_eq(ea, a1), Nat.is_eq(eh, h1)) == drop : Bool}
  for ih: {M.ah_has(M.ah_remove(rest, a1, h1), a2, h2) == M.ah_has(rest, a2, h2) : Bool}
  {M.ah_has(M.ah_remove_keep(drop, M.AH{ea, eh}, M.ah_remove(rest, a1, h1)), a2, h2) ==
   M.ah_has(M.AH{ea, eh} <> rest, a2, h2) : Bool}

def ah_has_remove_other_step(drop, ea, eh, a1, h1, a2, h2, rest, hne, hdrop, ih):
  match drop:
    case False{}:
      cong(Bool, Bool, M.ah_has(M.ah_remove(rest, a1, h1), a2, h2), M.ah_has(rest, a2, h2),
        x => Bool.or(Bool.and(Nat.is_eq(ea, a2), Nat.is_eq(eh, h2)), x), ih)
    case True{}:
      and_k(Nat.is_eq(ea, a1), Nat.is_eq(eh, h1),
        {M.ah_has(M.ah_remove(rest, a1, h1), a2, h2) ==
         Bool.or(Bool.and(Nat.is_eq(ea, a2), Nat.is_eq(eh, h2)), M.ah_has(rest, a2, h2)) : Bool},
        hdrop)(eq_a => eq_h =>
          ea_a1 = Arith.nat_eq_to_equal(ea, a1, eq_a)
          eh_h1 = Arith.nat_eq_to_equal(eh, h1, eq_h)
          e_head = Equal.trans(Bool,
            Bool.and(Nat.is_eq(ea, a2), Nat.is_eq(eh, h2)),
            Bool.and(Nat.is_eq(a2, a1), Nat.is_eq(h2, h1)),
            False{},
            Equal.trans(Bool,
              Bool.and(Nat.is_eq(ea, a2), Nat.is_eq(eh, h2)),
              Bool.and(Nat.is_eq(a1, a2), Nat.is_eq(h1, h2)),
              Bool.and(Nat.is_eq(a2, a1), Nat.is_eq(h2, h1)),
              Equal.trans(Bool,
                Bool.and(Nat.is_eq(ea, a2), Nat.is_eq(eh, h2)),
                Bool.and(Nat.is_eq(a1, a2), Nat.is_eq(eh, h2)),
                Bool.and(Nat.is_eq(a1, a2), Nat.is_eq(h1, h2)),
                cong(Nat, Bool, ea, a1, x => Bool.and(Nat.is_eq(x, a2), Nat.is_eq(eh, h2)), ea_a1),
                cong(Nat, Bool, eh, h1, x => Bool.and(Nat.is_eq(a1, a2), Nat.is_eq(x, h2)), eh_h1)),
              Equal.trans(Bool,
                Bool.and(Nat.is_eq(a1, a2), Nat.is_eq(h1, h2)),
                Bool.and(Nat.is_eq(a2, a1), Nat.is_eq(h1, h2)),
                Bool.and(Nat.is_eq(a2, a1), Nat.is_eq(h2, h1)),
                cong(Bool, Bool, Nat.is_eq(a1, a2), Nat.is_eq(a2, a1), x => Bool.and(x, Nat.is_eq(h1, h2)), nat_eq_sym(a1, a2)),
                cong(Bool, Bool, Nat.is_eq(h1, h2), Nat.is_eq(h2, h1), x => Bool.and(Nat.is_eq(a2, a1), x), nat_eq_sym(h1, h2)))),
            hne)
          %sym_f(Bool.and(Nat.is_eq(ea, a2), Nat.is_eq(eh, h2)), e_head) :
            {M.ah_has(M.ah_remove(rest, a1, h1), a2, h2) == Bool.or(_, M.ah_has(rest, a2, h2)) : Bool}
          ih)

law ah_has_remove_other:
  for xs: List<&2, M.AddrHash>
  for +a1: Nat
  for +h1: Nat
  for +a2: Nat
  for +h2: Nat
  for hne: {Bool.and(Nat.is_eq(a2, a1), Nat.is_eq(h2, h1)) == False{} : Bool}
  {M.ah_has(M.ah_remove(xs, a1, h1), a2, h2) == M.ah_has(xs, a2, h2) : Bool}

def ah_has_remove_other(xs, a1, h1, a2, h2, hne):
  match xs:
    case Nil{}:
      {==}
    case M.AH{+ea, +eh} <> +rest:
      dup_k(Bool, Bool.and(Nat.is_eq(a2, a1), Nat.is_eq(h2, h1)), False{},
        {M.ah_has(M.ah_remove(M.AH{ea, eh} <> rest, a1, h1), a2, h2) == M.ah_has(M.AH{ea, eh} <> rest, a2, h2) : Bool},
        hne)(hn1 => hn2 =>
          ah_has_remove_other_step(Bool.and(Nat.is_eq(ea, a1), Nat.is_eq(eh, h1)), ea, eh, a1, h1, a2, h2, rest, hn1, {==},
            ah_has_remove_other(rest, a1, h1, a2, h2, hn2)))

# Law 2: mailbox_send_receive_bookkeeping — receiving header helpers
law rh_get_put_same:
  for rhs: List<&2, M.RecvHdr>
  for +sender: Nat
  for +send_hash: Nat
  for recv_hash: Nat
  {M.rh_get(M.rh_put(rhs, sender, send_hash, recv_hash), sender, send_hash) == Some{recv_hash} : Maybe<&2, Nat>}

def rh_get_put_same(rhs, sender, send_hash, recv_hash):
  hsame = Arith.bool_and_intro(Nat.is_eq(sender, sender), Nat.is_eq(send_hash, send_hash),
    Arith.nat_eq_refl(sender), Arith.nat_eq_refl(send_hash))
  %sym_t(Bool.and(Nat.is_eq(sender, sender), Nat.is_eq(send_hash, send_hash)), hsame) :
    {M.pick_maybe_nat(_, recv_hash, M.rh_get(rhs, sender, send_hash)) == Some{recv_hash} : Maybe<&2, Nat>}
  {==}

law rh_get_put_other:
  for rhs: List<&2, M.RecvHdr>
  for +sender: Nat
  for +send_hash: Nat
  for recv_hash: Nat
  for +other_a: Nat
  for +other_h: Nat
  for hne: {Bool.and(Nat.is_eq(other_a, sender), Nat.is_eq(other_h, send_hash)) == False{} : Bool}
  {M.rh_get(M.rh_put(rhs, sender, send_hash, recv_hash), other_a, other_h) == M.rh_get(rhs, other_a, other_h) : Maybe<&2, Nat>}

def rh_get_put_other(rhs, sender, send_hash, recv_hash, other_a, other_h, hne):
  esym = Equal.trans(Bool,
    Bool.and(Nat.is_eq(sender, other_a), Nat.is_eq(send_hash, other_h)),
    Bool.and(Nat.is_eq(other_a, sender), Nat.is_eq(other_h, send_hash)),
    False{},
    Equal.trans(Bool,
      Bool.and(Nat.is_eq(sender, other_a), Nat.is_eq(send_hash, other_h)),
      Bool.and(Nat.is_eq(other_a, sender), Nat.is_eq(send_hash, other_h)),
      Bool.and(Nat.is_eq(other_a, sender), Nat.is_eq(other_h, send_hash)),
      cong(Bool, Bool, Nat.is_eq(sender, other_a), Nat.is_eq(other_a, sender),
        x => Bool.and(x, Nat.is_eq(send_hash, other_h)), nat_eq_sym(sender, other_a)),
      cong(Bool, Bool, Nat.is_eq(send_hash, other_h), Nat.is_eq(other_h, send_hash),
        x => Bool.and(Nat.is_eq(other_a, sender), x), nat_eq_sym(send_hash, other_h))),
    hne)
  %sym_f(Bool.and(Nat.is_eq(sender, other_a), Nat.is_eq(send_hash, other_h)), esym) :
    {M.pick_maybe_nat(_, recv_hash, M.rh_get(rhs, other_a, other_h)) == M.rh_get(rhs, other_a, other_h) : Maybe<&2, Nat>}
  {==}

def Laws.mailbox_send_receive_bookkeeping(ms, sender, recipient, send_hash, recv_hash, emb, other_a, other_h):
  match ms emb:
    case M.MBox{+unrec, +pend, +rhs, _, _, _} False{}:
      (ah_has_remove_self(M.ah_add(pend, recipient, send_hash), recipient, send_hash),
        (ah_has_add_self(unrec, recipient, send_hash),
          (hne => ah_has_remove_other(M.ah_add(pend, recipient, send_hash), recipient, send_hash, other_a, other_h, hne),
            (rh_get_put_same(rhs, sender, send_hash, recv_hash),
              (hne => rh_get_put_other(rhs, sender, send_hash, recv_hash, other_a, other_h, hne),
                (ah_has_add_self(unrec, recipient, send_hash),
                  (ah_has_add_self(pend, recipient, send_hash),
                    ({==}, {==}))))))))
    case M.MBox{+unrec, +pend, +rhs, _, _, _} True{}:
      (ah_has_remove_self(M.ah_add(pend, recipient, send_hash), recipient, send_hash),
        (ah_has_add_self(unrec, recipient, send_hash),
          (hne => ah_has_remove_other(M.ah_add(pend, recipient, send_hash), recipient, send_hash, other_a, other_h, hne),
            (rh_get_put_same(rhs, sender, send_hash, recv_hash),
              (hne => rh_get_put_other(rhs, sender, send_hash, recv_hash, other_a, other_h, hne),
                (ah_has_add_self(unrec, recipient, send_hash),
                  (ah_has_add_self(pend, recipient, send_hash),
                    ({==}, {==}))))))))

# =============================================================================
# Section 2: Subsystem 2 — Acknowledgement Recency (Laws 3-4)
# =============================================================================

# Law 3: recency_check_iff_spec
law recency_iff_spork:
  for -R: Type
  for +s: Bool
  for d: R
  {Bool.not(M.recency_is_ok(M.recency_check_spork(s))) == s : Bool}
  & {M.recency_verdict_eq(M.recency_check_spork(s), M.RecencyErrMissing{}) == False{} : Bool}
  & {M.recency_verdict_eq(M.recency_check_spork(s), M.RecencyErrStale{}) == s : Bool}
  & R

def recency_iff_spork(R, s, d):
  match s:
    case True{}:
      ({==}, ({==}, ({==}, d)))
    case False{}:
      ({==}, ({==}, ({==}, d)))

law recency_iff_canon:
  for -R: Type
  for +c: Bool
  for +ma_h: Nat
  for +min_h: Nat
  for d: R
  {Bool.not(M.recency_is_ok(M.recency_check_canon(c, ma_h, min_h))) ==
   Bool.or(Bool.not(c), Nat.is_lt(ma_h, min_h)) : Bool}
  & {M.recency_verdict_eq(M.recency_check_canon(c, ma_h, min_h), M.RecencyErrMissing{}) ==
     Bool.not(c) : Bool}
  & {M.recency_verdict_eq(M.recency_check_canon(c, ma_h, min_h), M.RecencyErrStale{}) ==
     Bool.and(c, Nat.is_lt(ma_h, min_h)) : Bool}
  & R

def recency_iff_canon(R, c, ma_h, min_h, d):
  match c:
    case False{}:
      ({==}, ({==}, ({==}, d)))
    case True{}:
      recency_iff_spork(R, Nat.is_lt(ma_h, min_h), d)

law recency_iff_parent:
  for -R: Type
  for +p: Bool
  for +canon: List<&2, M.HashHeight>
  for +sporks: List<&2, M.SporkRec>
  for +fht: Nat
  for +ma: M.HashHeight
  for d: R
  {Bool.not(M.recency_is_ok(M.recency_check_parent(p, canon, sporks, fht, ma))) ==
   Bool.and(Bool.not(p),
     Bool.or(Bool.not(M.hh_mem(canon, ma)),
             Nat.is_lt(M.hh_height(ma), M.min_ack_height(sporks, fht)))) : Bool}
  & {M.recency_verdict_eq(M.recency_check_parent(p, canon, sporks, fht, ma), M.RecencyErrMissing{}) ==
     Bool.and(Bool.not(p), Bool.not(M.hh_mem(canon, ma))) : Bool}
  & {M.recency_verdict_eq(M.recency_check_parent(p, canon, sporks, fht, ma), M.RecencyErrStale{}) ==
     Bool.and(Bool.not(p),
       Bool.and(M.hh_mem(canon, ma),
         Nat.is_lt(M.hh_height(ma), M.min_ack_height(sporks, fht)))) : Bool}
  & R

def recency_iff_parent(R, p, canon, sporks, fht, ma, d):
  match p:
    case True{}:
      ({==}, ({==}, ({==}, d)))
    case False{}:
      recency_iff_canon(R, M.hh_mem(canon, ma), M.hh_height(ma), M.min_ack_height(sporks, fht), d)

law spork_mem_le_min_ack_step:
  for enforced: Bool
  for +eh: Nat
  for +acc: Nat
  for +enf_h: Nat
  for hle: {Nat.is_le(enf_h, acc) == True{} : Bool}
  {Nat.is_le(enf_h, M.min_ack_step(enforced, eh, acc)) == True{} : Bool}

def spork_mem_le_min_ack_step(enforced, eh, acc, enf_h, hle):
  match enforced:
    case False{}:
      hle
    case True{}:
      Arith.nat_le_trans(enf_h, acc, M.nat_max(eh, acc), hle, nat_max_ge_r(eh, acc))

law spork_mem_here_le:
  for act: Bool
  for +eh: Nat
  for +rest: List<&2, M.SporkRec>
  for +enf_h: Nat
  for +fh: Nat
  for h_here: {M.spork_eq(M.Spork{act, eh}, M.Spork{True{}, enf_h}) == True{} : Bool}
  for henf: {Nat.is_le(enf_h, fh) == True{} : Bool}
  {Nat.is_le(enf_h, M.min_ack_height(M.Spork{act, eh} <> rest, fh)) == True{} : Bool}

def spork_mem_here_le(act, eh, rest, enf_h, fh, h_here, henf):
  match act:
    case False{}:
      Arith.absurd({Nat.is_le(enf_h, M.min_ack_height(M.Spork{False{}, eh} <> rest, fh)) == True{} : Bool},
        Arith.bool_false_ne_true(h_here))
    case True{}:
      dup_k(Nat, eh, enf_h,
        {Nat.is_le(enf_h, M.min_ack_height(M.Spork{True{}, eh} <> rest, fh)) == True{} : Bool},
        Arith.nat_eq_to_equal(eh, enf_h, h_here))(eq1 => eq2 =>
          hle_eh = Equal.trans(Bool, Nat.is_le(eh, fh), Nat.is_le(enf_h, fh), True{},
            cong(Nat, Bool, eh, enf_h, x => Nat.is_le(x, fh), eq1), henf)
          %sym_t(Nat.is_le(eh, fh), hle_eh) :
            {Nat.is_le(enf_h, M.min_ack_step(_, eh, M.min_ack_height(rest, fh))) == True{} : Bool}
          Equal.trans(Bool, Nat.is_le(enf_h, M.nat_max(eh, M.min_ack_height(rest, fh))),
            Nat.is_le(eh, M.nat_max(eh, M.min_ack_height(rest, fh))), True{},
            cong(Nat, Bool, enf_h, eh, x => Nat.is_le(x, M.nat_max(eh, M.min_ack_height(rest, fh))),
              Equal.sym(Nat, eh, enf_h, eq2)),
            nat_max_ge_l(eh, M.min_ack_height(rest, fh))))

law spork_mem_le_min_ack:
  for sporks: List<&2, M.SporkRec>
  for +enf_h: Nat
  for +fh: Nat
  for hmem: {M.spork_mem(sporks, M.Spork{True{}, enf_h}) == True{} : Bool}
  for henf: {Nat.is_le(enf_h, fh) == True{} : Bool}
  {Nat.is_le(enf_h, M.min_ack_height(sporks, fh)) == True{} : Bool}

def spork_mem_le_min_ack(sporks, enf_h, fh, hmem, henf):
  match sporks:
    case Nil{}:
      Arith.absurd({Nat.is_le(enf_h, 0n) == True{} : Bool}, Arith.bool_false_ne_true(hmem))
    case M.Spork{+act, +eh} <> +rest:
      dup_k(Bool, Nat.is_le(enf_h, fh), True{},
        {Nat.is_le(enf_h, M.min_ack_height(M.Spork{act, eh} <> rest, fh)) == True{} : Bool}, henf)(he1 => he2 =>
          or_true_k(M.spork_eq(M.Spork{act, eh}, M.Spork{True{}, enf_h}), M.spork_mem(rest, M.Spork{True{}, enf_h}),
            {Nat.is_le(enf_h, M.min_ack_height(M.Spork{act, eh} <> rest, fh)) == True{} : Bool}, hmem)(
            h_here => spork_mem_here_le(act, eh, rest, enf_h, fh, h_here, he1),
            h_rest =>
              spork_mem_le_min_ack_step(Bool.and(act, Nat.is_le(eh, fh)), eh, M.min_ack_height(rest, fh), enf_h,
                spork_mem_le_min_ack(rest, enf_h, fh, h_rest, he2))))

law min_ack_future_spork:
  for sporks: List<&2, M.SporkRec>
  for +fht: Nat
  for +eh: Nat
  for hlt: {Nat.is_lt(fht, eh) == True{} : Bool}
  {M.min_ack_height(M.Spork{True{}, eh} <> sporks, fht) == M.min_ack_height(sporks, fht) : Nat}

def min_ack_future_spork(sporks, fht, eh, hlt):
  h_not_le = Arith.nat_le_false_of_lt(fht, eh, hlt)
  %sym_f(Nat.is_le(eh, fht), h_not_le) :
    {M.min_ack_step(_, eh, M.min_ack_height(sporks, fht)) == M.min_ack_height(sporks, fht) : Nat}
  {==}

def Laws.recency_check_iff_spec(dp, frontier, canon, sporks, is_emb, ma, eh):
  match dp frontier is_emb:
    case False{} M.HH{+fh, +fht} _:
      ({==}, ({==}, ({==},
        (hsp => henf => spork_mem_le_min_ack(sporks, eh, fht, hsp, henf),
          ({==}, hlt => min_ack_future_spork(sporks, fht, eh, hlt))))))
    case True{} M.HH{+fh, +fht} True{}:
      ({==}, ({==}, ({==},
        (hsp => henf => spork_mem_le_min_ack(sporks, eh, fht, hsp, henf),
          ({==}, hlt => min_ack_future_spork(sporks, fht, eh, hlt))))))
    case True{} M.HH{+fh, +fht} False{}:
      recency_iff_parent(
        ({M.spork_mem(sporks, M.Spork{True{}, eh}) == True{} : Bool} ->
         {Nat.is_le(eh, fht) == True{} : Bool} ->
         {Nat.is_le(eh, M.min_ack_height(sporks, fht)) == True{} : Bool})
        & {M.min_ack_height(M.Spork{False{}, eh} <> sporks, fht) == M.min_ack_height(sporks, fht) : Nat}
        & ({Nat.is_lt(fht, eh) == True{} : Bool} ->
           {M.min_ack_height(M.Spork{True{}, eh} <> sporks, fht) == M.min_ack_height(sporks, fht) : Nat}),
        M.hh_eq(ma, M.HH{fh, fht}), canon, sporks, fht, ma,
        (hsp => henf => spork_mem_le_min_ack(sporks, eh, fht, hsp, henf),
          ({==}, hlt => min_ack_future_spork(sporks, fht, eh, hlt))))

# Law 4: recency_evicts_failing_block_and_descendants
law evict_partition_step:
  for ok: Bool
  for b: M.PoolBlock
  for rest: List<&2, M.PoolBlock>
  for rec: M.EvictRes
  for ih: {List.append(&2, M.PoolBlock, M.evict_kept(rec), M.evict_evicted(rec)) == rest : List<&2, M.PoolBlock>}
  {List.append(&2, M.PoolBlock, M.evict_kept(M.evict_step(ok, b, rest, rec)), M.evict_evicted(M.evict_step(ok, b, rest, rec))) ==
   b <> rest : List<&2, M.PoolBlock>}

def evict_partition_step(ok, b, rest, rec, ih):
  match ok rec:
    case True{} M.EvictOut{k, e}:
      cong(List<&2, M.PoolBlock>, List<&2, M.PoolBlock>, List.append(&2, M.PoolBlock, k, e), rest, tl => b <> tl, ih)
    case False{} _:
      {==}

law evict_partition:
  for blocks: List<&2, M.PoolBlock>
  for +req: M.RecencyReq
  {List.append(&2, M.PoolBlock,
     M.evict_kept(M.filter_uncommitted_recency(blocks, req)),
     M.evict_evicted(M.filter_uncommitted_recency(blocks, req))) == blocks : List<&2, M.PoolBlock>}

def evict_partition(blocks, req):
  match blocks:
    case Nil{}:
      {==}
    case +b <> +rest:
      evict_partition_step(
        M.recency_is_ok(M.recency_check(req, M.pb_is_embedded(b), M.pb_ma(b))),
        b, rest, M.filter_uncommitted_recency(rest, req),
        evict_partition(rest, req))

law evict_kept_ok_step:
  for ok: Bool
  for +b: M.PoolBlock
  for rest: List<&2, M.PoolBlock>
  for rec: M.EvictRes
  for +req: M.RecencyReq
  for hok: {M.recency_is_ok(M.recency_check(req, M.pb_is_embedded(b), M.pb_ma(b))) == ok : Bool}
  for ih: {M.all_recency_ok(M.evict_kept(rec), req) == True{} : Bool}
  {M.all_recency_ok(M.evict_kept(M.evict_step(ok, b, rest, rec)), req) == True{} : Bool}

def evict_kept_ok_step(ok, b, rest, rec, req, hok, ih):
  match ok rec:
    case True{} M.EvictOut{k, _}:
      Arith.bool_and_intro(M.recency_is_ok(M.recency_check(req, M.pb_is_embedded(b), M.pb_ma(b))),
        M.all_recency_ok(k, req), hok, ih)
    case False{} _:
      {==}

law evict_kept_all_ok:
  for blocks: List<&2, M.PoolBlock>
  for +req: M.RecencyReq
  {M.all_recency_ok(M.evict_kept(M.filter_uncommitted_recency(blocks, req)), req) == True{} : Bool}

def evict_kept_all_ok(blocks, req):
  match blocks:
    case Nil{}:
      {==}
    case +b <> +rest:
      evict_kept_ok_step(
        M.recency_is_ok(M.recency_check(req, M.pb_is_embedded(b), M.pb_ma(b))),
        b, rest, M.filter_uncommitted_recency(rest, req), req, {==},
        evict_kept_all_ok(rest, req))

law evict_prefix_fail:
  for prefix: List<&2, M.PoolBlock>
  for +bad: M.PoolBlock
  for +desc: List<&2, M.PoolBlock>
  for +req: M.RecencyReq
  for hpre: {M.all_recency_ok(prefix, req) == True{} : Bool}
  for hbad: {M.recency_is_ok(M.recency_check(req, M.pb_is_embedded(bad), M.pb_ma(bad))) == False{} : Bool}
  {M.filter_uncommitted_recency(List.append(&2, M.PoolBlock, prefix, bad <> desc), req) ==
   M.EvictOut{prefix, bad <> desc} : M.EvictRes}

def evict_prefix_fail(prefix, bad, desc, req, hpre, hbad):
  match prefix:
    case Nil{}:
      %sym_f(M.recency_is_ok(M.recency_check(req, M.pb_is_embedded(bad), M.pb_ma(bad))), hbad) :
        {M.evict_step(_, bad, desc, M.filter_uncommitted_recency(desc, req)) == M.EvictOut{Nil{}, bad <> desc} : M.EvictRes}
      {==}
    case +p <> +pt:
      and_k(M.recency_is_ok(M.recency_check(req, M.pb_is_embedded(p), M.pb_ma(p))), M.all_recency_ok(pt, req),
        {M.filter_uncommitted_recency(p <> List.append(&2, M.PoolBlock, pt, bad <> desc), req) ==
         M.EvictOut{p <> pt, bad <> desc} : M.EvictRes}, hpre)(hp_ok => hpt_ok =>
          %sym_t(M.recency_is_ok(M.recency_check(req, M.pb_is_embedded(p), M.pb_ma(p))), hp_ok) :
            {M.evict_step(_, p, List.append(&2, M.PoolBlock, pt, bad <> desc),
               M.filter_uncommitted_recency(List.append(&2, M.PoolBlock, pt, bad <> desc), req)) ==
             M.EvictOut{p <> pt, bad <> desc} : M.EvictRes}
          ih = evict_prefix_fail(pt, bad, desc, req, hpt_ok, hbad)
          %Equal.sym(M.EvictRes,
            M.filter_uncommitted_recency(List.append(&2, M.PoolBlock, pt, bad <> desc), req),
            M.EvictOut{pt, bad <> desc}, ih) :
            {M.evict_step(True{}, p, List.append(&2, M.PoolBlock, pt, bad <> desc), _) ==
             M.EvictOut{p <> pt, bad <> desc} : M.EvictRes}
          {==})

def Laws.recency_evicts_failing_block_and_descendants(req, blocks, prefix, bad, desc):
  (evict_partition(blocks, req),
    (evict_kept_all_ok(blocks, req),
      (hpre => hbad => evict_prefix_fail(prefix, bad, desc, req, hpre, hbad))))

# =============================================================================
# Section 3: Subsystem 3 — AccountPool (Laws 5-8)
# =============================================================================

# Law 5: pool_priority_order_and_tiebreak
law fork_beats_pri_irrefl:
  for +p: Nat
  for +bp: Nat
  for +h: Nat
  {M.fork_beats_pri(p, bp, h, p, bp, h) == False{} : Bool}

def fork_beats_pri_irrefl(p, bp, h):
  ecmp = Arith.cmp_refl(Nat.mul(p, 1n+bp))
  %Equal.sym(Cmp, Nat.cmp(Nat.mul(p, 1n+bp), Nat.mul(p, 1n+bp)), EQ{}, ecmp) :
    {M.fork_beats_cmp(_, h, h) == False{} : Bool}
  Arith.nat_lt_irrefl(h)

law fork_beats_pri_asym_step:
  for c12: Cmp
  for +p1: Nat
  for +b1p: Nat
  for +h1: Nat
  for +p2: Nat
  for +b2p: Nat
  for +h2: Nat
  for ec12: {Nat.cmp(Nat.mul(p1, 1n+b2p), Nat.mul(p2, 1n+b1p)) == c12 : Cmp}
  for h12: {M.fork_beats_cmp(c12, h1, h2) == True{} : Bool}
  {M.fork_beats_pri(p2, b2p, h2, p1, b1p, h1) == False{} : Bool}

def fork_beats_pri_asym_step(c12, p1, b1p, h1, p2, b2p, h2, ec12, h12):
  match c12:
    case LT{}:
      Arith.absurd({M.fork_beats_pri(p2, b2p, h2, p1, b1p, h1) == False{} : Bool}, Arith.bool_false_ne_true(h12))
    case GT{}:
      hlt = cmp_gt_to_lt(Nat.mul(p1, 1n+b2p), Nat.mul(p2, 1n+b1p), ec12)
      ec21 = lt_to_cmp_lt(Nat.mul(p2, 1n+b1p), Nat.mul(p1, 1n+b2p), hlt)
      %Equal.sym(Cmp, Nat.cmp(Nat.mul(p2, 1n+b1p), Nat.mul(p1, 1n+b2p)), LT{}, ec21) :
        {M.fork_beats_cmp(_, h2, h1) == False{} : Bool}
      {==}
    case EQ{}:
      eq = cmp_eq_to_equal(Nat.mul(p1, 1n+b2p), Nat.mul(p2, 1n+b1p), ec12)
      ec21 = equal_to_cmp_eq(Nat.mul(p2, 1n+b1p), Nat.mul(p1, 1n+b2p),
               Equal.sym(Nat, Nat.mul(p1, 1n+b2p), Nat.mul(p2, 1n+b1p), eq))
      %Equal.sym(Cmp, Nat.cmp(Nat.mul(p2, 1n+b1p), Nat.mul(p1, 1n+b2p)), EQ{}, ec21) :
        {M.fork_beats_cmp(_, h2, h1) == False{} : Bool}
      Arith.nat_lt_false_of_le(h2, h1, Arith.nat_lt_implies_le(h1, h2, h12))

law fork_beats_pri_trans_step:
  for c12: Cmp
  for c23: Cmp
  for +p1: Nat
  for +b1p: Nat
  for +h1: Nat
  for +p2: Nat
  for +b2p: Nat
  for +h2: Nat
  for +p3: Nat
  for +b3p: Nat
  for +h3: Nat
  for ec12: {Nat.cmp(Nat.mul(p1, 1n+b2p), Nat.mul(p2, 1n+b1p)) == c12 : Cmp}
  for ec23: {Nat.cmp(Nat.mul(p2, 1n+b3p), Nat.mul(p3, 1n+b2p)) == c23 : Cmp}
  for h12: {M.fork_beats_cmp(c12, h1, h2) == True{} : Bool}
  for h23: {M.fork_beats_cmp(c23, h2, h3) == True{} : Bool}
  {M.fork_beats_pri(p1, b1p, h1, p3, b3p, h3) == True{} : Bool}

def fork_beats_pri_trans_step(c12, c23, p1, b1p, h1, p2, b2p, h2, p3, b3p, h3, ec12, ec23, h12, h23):
  match c12 c23:
    case LT{} _:
      Arith.absurd({M.fork_beats_pri(p1, b1p, h1, p3, b3p, h3) == True{} : Bool}, Arith.bool_false_ne_true(h12))
    case _ LT{}:
      Arith.absurd({M.fork_beats_pri(p1, b1p, h1, p3, b3p, h3) == True{} : Bool}, Arith.bool_false_ne_true(h23))
    case GT{} GT{}:
      +b1 = {1n+b1p : Nat}
      +b2 = {1n+b2p : Nat}
      +b3 = {1n+b3p : Nat}
      # p2*b1 < p1*b2 and p3*b2 < p2*b3
      hlt12 = nat_mul_lt_compat_pos_r(Nat.mul(p2, b1), Nat.mul(p1, b2), b3p, cmp_gt_to_lt(Nat.mul(p1, b2), Nat.mul(p2, b1), ec12))
      hlt23 = nat_mul_lt_compat_pos_r(Nat.mul(p3, b2), Nat.mul(p2, b3), b1p, cmp_gt_to_lt(Nat.mul(p2, b3), Nat.mul(p3, b2), ec23))
      # (p3*b1)*b2 == (p3*b2)*b1 < (p2*b3)*b1 == (p2*b1)*b3 < (p1*b2)*b3 == (p1*b3)*b2
      h_s1 = Equal.trans(Bool,
        Nat.is_lt(Nat.mul(Nat.mul(p3, b1), b2), Nat.mul(Nat.mul(p2, b1), b3)),
        Nat.is_lt(Nat.mul(Nat.mul(p3, b2), b1), Nat.mul(Nat.mul(p2, b3), b1)),
        True{},
        Equal.trans(Bool,
          Nat.is_lt(Nat.mul(Nat.mul(p3, b1), b2), Nat.mul(Nat.mul(p2, b1), b3)),
          Nat.is_lt(Nat.mul(Nat.mul(p3, b2), b1), Nat.mul(Nat.mul(p2, b1), b3)),
          Nat.is_lt(Nat.mul(Nat.mul(p3, b2), b1), Nat.mul(Nat.mul(p2, b3), b1)),
          cong(Nat, Bool, Nat.mul(Nat.mul(p3, b1), b2), Nat.mul(Nat.mul(p3, b2), b1),
            x => Nat.is_lt(x, Nat.mul(Nat.mul(p2, b1), b3)), mul_swap_mid(p3, b1, b2)),
          cong(Nat, Bool, Nat.mul(Nat.mul(p2, b1), b3), Nat.mul(Nat.mul(p2, b3), b1),
            x => Nat.is_lt(Nat.mul(Nat.mul(p3, b2), b1), x), mul_swap_mid(p2, b1, b3))),
        hlt23)
      h_s2 = Equal.trans(Bool,
        Nat.is_lt(Nat.mul(Nat.mul(p2, b1), b3), Nat.mul(Nat.mul(p1, b3), b2)),
        Nat.is_lt(Nat.mul(Nat.mul(p2, b1), b3), Nat.mul(Nat.mul(p1, b2), b3)),
        True{},
        cong(Nat, Bool, Nat.mul(Nat.mul(p1, b3), b2), Nat.mul(Nat.mul(p1, b2), b3),
          x => Nat.is_lt(Nat.mul(Nat.mul(p2, b1), b3), x), mul_swap_mid(p1, b3, b2)),
        hlt12)
      hlt13 = nat_mul_lt_cancel_pos_r(Nat.mul(p3, b1), Nat.mul(p1, b3), b2p,
        nat_lt_trans(Nat.mul(Nat.mul(p3, b1), b2), Nat.mul(Nat.mul(p2, b1), b3), Nat.mul(Nat.mul(p1, b3), b2), h_s1, h_s2))
      ec13 = lt_to_cmp_gt(Nat.mul(p1, b3), Nat.mul(p3, b1), hlt13)
      %Equal.sym(Cmp, Nat.cmp(Nat.mul(p1, b3), Nat.mul(p3, b1)), GT{}, ec13) :
        {M.fork_beats_cmp(_, h1, h3) == True{} : Bool}
      {==}
    case GT{} EQ{}:
      +b1 = {1n+b1p : Nat}
      +b2 = {1n+b2p : Nat}
      +b3 = {1n+b3p : Nat}
      hlt12 = nat_mul_lt_compat_pos_r(Nat.mul(p2, b1), Nat.mul(p1, b2), b3p, cmp_gt_to_lt(Nat.mul(p1, b2), Nat.mul(p2, b1), ec12))
      eq23 = Equal.sym(Nat, Nat.mul(p2, b3), Nat.mul(p3, b2), cmp_eq_to_equal(Nat.mul(p2, b3), Nat.mul(p3, b2), ec23))
      # (p3*b1)*b2 == (p3*b2)*b1 == (p2*b3)*b1 == (p2*b1)*b3
      e_lhs = Equal.trans(Nat, Nat.mul(Nat.mul(p3, b1), b2), Nat.mul(Nat.mul(p2, b3), b1), Nat.mul(Nat.mul(p2, b1), b3),
        Equal.trans(Nat, Nat.mul(Nat.mul(p3, b1), b2), Nat.mul(Nat.mul(p3, b2), b1), Nat.mul(Nat.mul(p2, b3), b1),
          mul_swap_mid(p3, b1, b2),
          cong(Nat, Nat, Nat.mul(p3, b2), Nat.mul(p2, b3), x => Nat.mul(x, b1), eq23)),
        mul_swap_mid(p2, b3, b1))
      h_scaled = Equal.trans(Bool,
        Nat.is_lt(Nat.mul(Nat.mul(p3, b1), b2), Nat.mul(Nat.mul(p1, b3), b2)),
        Nat.is_lt(Nat.mul(Nat.mul(p2, b1), b3), Nat.mul(Nat.mul(p1, b2), b3)),
        True{},
        Equal.trans(Bool,
          Nat.is_lt(Nat.mul(Nat.mul(p3, b1), b2), Nat.mul(Nat.mul(p1, b3), b2)),
          Nat.is_lt(Nat.mul(Nat.mul(p2, b1), b3), Nat.mul(Nat.mul(p1, b3), b2)),
          Nat.is_lt(Nat.mul(Nat.mul(p2, b1), b3), Nat.mul(Nat.mul(p1, b2), b3)),
          cong(Nat, Bool, Nat.mul(Nat.mul(p3, b1), b2), Nat.mul(Nat.mul(p2, b1), b3),
            x => Nat.is_lt(x, Nat.mul(Nat.mul(p1, b3), b2)), e_lhs),
          cong(Nat, Bool, Nat.mul(Nat.mul(p1, b3), b2), Nat.mul(Nat.mul(p1, b2), b3),
            x => Nat.is_lt(Nat.mul(Nat.mul(p2, b1), b3), x), mul_swap_mid(p1, b3, b2))),
        hlt12)
      ec13 = lt_to_cmp_gt(Nat.mul(p1, b3), Nat.mul(p3, b1), nat_mul_lt_cancel_pos_r(Nat.mul(p3, b1), Nat.mul(p1, b3), b2p, h_scaled))
      %Equal.sym(Cmp, Nat.cmp(Nat.mul(p1, b3), Nat.mul(p3, b1)), GT{}, ec13) :
        {M.fork_beats_cmp(_, h1, h3) == True{} : Bool}
      {==}
    case EQ{} GT{}:
      +b1 = {1n+b1p : Nat}
      +b2 = {1n+b2p : Nat}
      +b3 = {1n+b3p : Nat}
      eq12 = cmp_eq_to_equal(Nat.mul(p1, b2), Nat.mul(p2, b1), ec12)
      hlt23 = nat_mul_lt_compat_pos_r(Nat.mul(p3, b2), Nat.mul(p2, b3), b1p, cmp_gt_to_lt(Nat.mul(p2, b3), Nat.mul(p3, b2), ec23))
      # (p1*b3)*b2 == (p1*b2)*b3 == (p2*b1)*b3 == (p2*b3)*b1
      e_rhs = Equal.trans(Nat, Nat.mul(Nat.mul(p1, b3), b2), Nat.mul(Nat.mul(p2, b1), b3), Nat.mul(Nat.mul(p2, b3), b1),
        Equal.trans(Nat, Nat.mul(Nat.mul(p1, b3), b2), Nat.mul(Nat.mul(p1, b2), b3), Nat.mul(Nat.mul(p2, b1), b3),
          mul_swap_mid(p1, b3, b2),
          cong(Nat, Nat, Nat.mul(p1, b2), Nat.mul(p2, b1), x => Nat.mul(x, b3), eq12)),
        mul_swap_mid(p2, b1, b3))
      h_scaled = Equal.trans(Bool,
        Nat.is_lt(Nat.mul(Nat.mul(p3, b1), b2), Nat.mul(Nat.mul(p1, b3), b2)),
        Nat.is_lt(Nat.mul(Nat.mul(p3, b2), b1), Nat.mul(Nat.mul(p2, b3), b1)),
        True{},
        Equal.trans(Bool,
          Nat.is_lt(Nat.mul(Nat.mul(p3, b1), b2), Nat.mul(Nat.mul(p1, b3), b2)),
          Nat.is_lt(Nat.mul(Nat.mul(p3, b2), b1), Nat.mul(Nat.mul(p1, b3), b2)),
          Nat.is_lt(Nat.mul(Nat.mul(p3, b2), b1), Nat.mul(Nat.mul(p2, b3), b1)),
          cong(Nat, Bool, Nat.mul(Nat.mul(p3, b1), b2), Nat.mul(Nat.mul(p3, b2), b1),
            x => Nat.is_lt(x, Nat.mul(Nat.mul(p1, b3), b2)), mul_swap_mid(p3, b1, b2)),
          cong(Nat, Bool, Nat.mul(Nat.mul(p1, b3), b2), Nat.mul(Nat.mul(p2, b3), b1),
            x => Nat.is_lt(Nat.mul(Nat.mul(p3, b2), b1), x), e_rhs)),
        hlt23)
      ec13 = lt_to_cmp_gt(Nat.mul(p1, b3), Nat.mul(p3, b1), nat_mul_lt_cancel_pos_r(Nat.mul(p3, b1), Nat.mul(p1, b3), b2p, h_scaled))
      %Equal.sym(Cmp, Nat.cmp(Nat.mul(p1, b3), Nat.mul(p3, b1)), GT{}, ec13) :
        {M.fork_beats_cmp(_, h1, h3) == True{} : Bool}
      {==}
    case EQ{} EQ{}:
      +b1 = {1n+b1p : Nat}
      +b2 = {1n+b2p : Nat}
      +b3 = {1n+b3p : Nat}
      eq12 = cmp_eq_to_equal(Nat.mul(p1, b2), Nat.mul(p2, b1), ec12)
      eq23 = cmp_eq_to_equal(Nat.mul(p2, b3), Nat.mul(p3, b2), ec23)
      # (p1*b3)*b2 == (p1*b2)*b3 == (p2*b1)*b3 == (p2*b3)*b1 == (p3*b2)*b1 == (p3*b1)*b2
      e_a = Equal.trans(Nat, Nat.mul(Nat.mul(p1, b3), b2), Nat.mul(Nat.mul(p1, b2), b3), Nat.mul(Nat.mul(p2, b1), b3),
        mul_swap_mid(p1, b3, b2), cong(Nat, Nat, Nat.mul(p1, b2), Nat.mul(p2, b1), x => Nat.mul(x, b3), eq12))
      e_b = Equal.trans(Nat, Nat.mul(Nat.mul(p2, b1), b3), Nat.mul(Nat.mul(p2, b3), b1), Nat.mul(Nat.mul(p3, b2), b1),
        mul_swap_mid(p2, b1, b3), cong(Nat, Nat, Nat.mul(p2, b3), Nat.mul(p3, b2), x => Nat.mul(x, b1), eq23))
      e_c = Equal.trans(Nat, Nat.mul(Nat.mul(p1, b3), b2), Nat.mul(Nat.mul(p3, b2), b1), Nat.mul(Nat.mul(p3, b1), b2),
        Equal.trans(Nat, Nat.mul(Nat.mul(p1, b3), b2), Nat.mul(Nat.mul(p2, b1), b3), Nat.mul(Nat.mul(p3, b2), b1), e_a, e_b),
        mul_swap_mid(p3, b2, b1))
      eq13 = nat_mul_eq_cancel_pos_r(Nat.mul(p1, b3), Nat.mul(p3, b1), b2p, e_c)
      ec13 = equal_to_cmp_eq(Nat.mul(p1, b3), Nat.mul(p3, b1), eq13)
      %Equal.sym(Cmp, Nat.cmp(Nat.mul(p1, b3), Nat.mul(p3, b1)), EQ{}, ec13) :
        {M.fork_beats_cmp(_, h1, h3) == True{} : Bool}
      nat_lt_trans(h1, h2, h3, h12, h23)

law nat_lt_or_gt_of_neq:
  for a: Nat
  for b: Nat
  for hne: {Nat.is_eq(a, b) == False{} : Bool}
  {Bool.or(Nat.is_lt(a, b), Nat.is_lt(b, a)) == True{} : Bool}

def nat_lt_or_gt_of_neq(a, b, hne):
  match a b:
    case 0n 0n:
      Arith.absurd({False{} == True{} : Bool}, Arith.bool_true_ne_false(hne))
    case 0n 1n+bp:
      {==}
    case 1n+ap 0n:
      {==}
    case 1n+ap 1n+bp:
      nat_lt_or_gt_of_neq(ap, bp, hne)

law fork_beats_pri_total_step:
  for c12: Cmp
  for +p1: Nat
  for +b1p: Nat
  for +h1: Nat
  for +p2: Nat
  for +b2p: Nat
  for +h2: Nat
  for ec12: {Nat.cmp(Nat.mul(p1, 1n+b2p), Nat.mul(p2, 1n+b1p)) == c12 : Cmp}
  for hne: {Nat.is_eq(h1, h2) == False{} : Bool}
  {Bool.or(M.fork_beats_cmp(c12, h1, h2), M.fork_beats_pri(p2, b2p, h2, p1, b1p, h1)) == True{} : Bool}

def fork_beats_pri_total_step(c12, p1, b1p, h1, p2, b2p, h2, ec12, hne):
  match c12:
    case GT{}:
      {==}
    case LT{}:
      hlt = Equal.cong(Cmp, Bool, Cmp.is_lt, Nat.cmp(Nat.mul(p1, 1n+b2p), Nat.mul(p2, 1n+b1p)), LT{}, ec12)
      ec21 = lt_to_cmp_gt(Nat.mul(p2, 1n+b1p), Nat.mul(p1, 1n+b2p), hlt)
      %Equal.sym(Cmp, Nat.cmp(Nat.mul(p2, 1n+b1p), Nat.mul(p1, 1n+b2p)), GT{}, ec21) :
        {M.fork_beats_cmp(_, h2, h1) == True{} : Bool}
      {==}
    case EQ{}:
      eq = cmp_eq_to_equal(Nat.mul(p1, 1n+b2p), Nat.mul(p2, 1n+b1p), ec12)
      ec21 = equal_to_cmp_eq(Nat.mul(p2, 1n+b1p), Nat.mul(p1, 1n+b2p),
               Equal.sym(Nat, Nat.mul(p1, 1n+b2p), Nat.mul(p2, 1n+b1p), eq))
      %Equal.sym(Cmp, Nat.cmp(Nat.mul(p2, 1n+b1p), Nat.mul(p1, 1n+b2p)), EQ{}, ec21) :
        {Bool.or(Nat.is_lt(h1, h2), M.fork_beats_cmp(_, h2, h1)) == True{} : Bool}
      nat_lt_or_gt_of_neq(h1, h2, hne)

law tiebreak_wins:
  for +p1: Nat
  for +b1p: Nat
  for +h1: Nat
  for +p2: Nat
  for +b2p: Nat
  for +h2: Nat
  for heq: {Nat.mul(p1, 1n+b2p) == Nat.mul(p2, 1n+b1p) : Nat}
  for hlt: {Nat.is_lt(h1, h2) == True{} : Bool}
  {M.fork_beats_pri(p1, b1p, h1, p2, b2p, h2) == True{} : Bool}

def tiebreak_wins(p1, b1p, h1, p2, b2p, h2, heq, hlt):
  ec12 = equal_to_cmp_eq(Nat.mul(p1, 1n+b2p), Nat.mul(p2, 1n+b1p), heq)
  %Equal.sym(Cmp, Nat.cmp(Nat.mul(p1, 1n+b2p), Nat.mul(p2, 1n+b1p)), EQ{}, ec12) :
    {M.fork_beats_cmp(_, h1, h2) == True{} : Bool}
  hlt

law tiebreak_loses:
  for +p1: Nat
  for +b1p: Nat
  for +h1: Nat
  for +p2: Nat
  for +b2p: Nat
  for +h2: Nat
  for heq: {Nat.mul(p1, 1n+b2p) == Nat.mul(p2, 1n+b1p) : Nat}
  for hlt: {Nat.is_lt(h1, h2) == True{} : Bool}
  {M.fork_beats_pri(p2, b2p, h2, p1, b1p, h1) == False{} : Bool}

def tiebreak_loses(p1, b1p, h1, p2, b2p, h2, heq, hlt):
  ec21 = equal_to_cmp_eq(Nat.mul(p2, 1n+b1p), Nat.mul(p1, 1n+b2p),
           Equal.sym(Nat, Nat.mul(p1, 1n+b2p), Nat.mul(p2, 1n+b1p), heq))
  %Equal.sym(Cmp, Nat.cmp(Nat.mul(p2, 1n+b1p), Nat.mul(p1, 1n+b2p)), EQ{}, ec21) :
    {M.fork_beats_cmp(_, h2, h1) == False{} : Bool}
  Arith.nat_lt_false_of_le(h2, h1, Arith.nat_lt_implies_le(h1, h2, hlt))

def Laws.pool_priority_order_and_tiebreak(a, b, c):
  match a b c:
    case M.PBlock{_, +h1, _, _, _, _, +p1, +b1p, _} M.PBlock{_, +h2, _, _, _, _, +p2, +b2p, _} M.PBlock{_, +h3, _, _, _, _, +p3, +b3p, _}:
      (fork_beats_pri_irrefl(p1, b1p, h1),
        (hab => fork_beats_pri_asym_step(Nat.cmp(Nat.mul(p1, 1n+b2p), Nat.mul(p2, 1n+b1p)), p1, b1p, h1, p2, b2p, h2, {==}, hab),
          (hab => hbc => fork_beats_pri_trans_step(
             Nat.cmp(Nat.mul(p1, 1n+b2p), Nat.mul(p2, 1n+b1p)),
             Nat.cmp(Nat.mul(p2, 1n+b3p), Nat.mul(p3, 1n+b2p)),
             p1, b1p, h1, p2, b2p, h2, p3, b3p, h3, {==}, {==}, hab, hbc),
            (hne => fork_beats_pri_total_step(Nat.cmp(Nat.mul(p1, 1n+b2p), Nat.mul(p2, 1n+b1p)), p1, b1p, h1, p2, b2p, h2, {==}, hne),
              heq => hlt =>
                dup_k(Nat, Nat.mul(p1, 1n+b2p), Nat.mul(p2, 1n+b1p),
                  {M.fork_beats_pri(p1, b1p, h1, p2, b2p, h2) == True{} : Bool}
                  & {M.fork_beats_pri(p2, b2p, h2, p1, b1p, h1) == False{} : Bool}, heq)(eq1 => eq2 =>
                    dup_k(Bool, Nat.is_lt(h1, h2), True{},
                      {M.fork_beats_pri(p1, b1p, h1, p2, b2p, h2) == True{} : Bool}
                      & {M.fork_beats_pri(p2, b2p, h2, p1, b1p, h1) == False{} : Bool}, hlt)(hl1 => hl2 =>
                        (tiebreak_wins(p1, b1p, h1, p2, b2p, h2, eq1, hl1),
                         tiebreak_loses(p1, b1p, h1, p2, b2p, h2, eq2, hl2))))))))

# Shared AccountPool prefix-traversal lemmas for Laws 6, 7, 8
def pool_walk_prepend(prefix: List<&2, M.PoolBlock>, res: M.PoolWalkRes) -> M.PoolWalkRes:
  match res:
    case M.PWalk{st, bs1}:
      M.PWalk{st, List.append(&2, M.PoolBlock, prefix, bs1)}

law pool_walk_cons_prepend:
  for b: M.PoolBlock
  for prefix: List<&2, M.PoolBlock>
  for res: M.PoolWalkRes
  {M.pool_walk_cons(b, pool_walk_prepend(prefix, res)) == pool_walk_prepend(b <> prefix, res) : M.PoolWalkRes}

def pool_walk_cons_prepend(b, prefix, res):
  match res:
    case M.PWalk{st, bs1}:
      {==}

law chain_tip_height_ge_base:
  for bs: List<&2, M.PoolBlock>
  for +base_h: Nat
  for +base_hash: Nat
  for hc: {M.chain_contiguous(bs, base_h, base_hash) == True{} : Bool}
  {Nat.is_le(base_h, M.chain_tip_height(bs, base_h)) == True{} : Bool}

def chain_tip_height_ge_base(bs, base_h, base_hash, hc):
  match bs:
    case Nil{}:
      Arith.nat_le_refl(base_h)
    case M.PBlock{+bh, +bhash, +bprev, _, _, _, _, _, _} <> +rest:
      and_k(Bool.and(Nat.is_eq(bh, 1n+base_h), Nat.is_eq(bprev, base_hash)),
        M.chain_contiguous(rest, bh, bhash),
        {Nat.is_le(base_h, M.chain_tip_height(rest, bh)) == True{} : Bool}, hc)(h_hd => h_tl =>
          eq_bh = Arith.nat_eq_to_equal(bh, 1n+base_h, Arith.bool_and_elim_l(Nat.is_eq(bh, 1n+base_h), Nat.is_eq(bprev, base_hash), h_hd))
          h_base_le_bh = Equal.trans(Bool, Nat.is_le(base_h, bh), Nat.is_le(base_h, 1n+base_h), True{},
            cong(Nat, Bool, bh, 1n+base_h, x => Nat.is_le(base_h, x), eq_bh),
            Arith.nat_lt_implies_le(base_h, 1n+base_h, Arith.nat_lt_succ_self(base_h)))
          Arith.nat_le_trans(base_h, bh, M.chain_tip_height(rest, bh), h_base_le_bh,
            chain_tip_height_ge_base(rest, bh, bhash, h_tl)))

law pool_walk_prepend_nil:
  for res: M.PoolWalkRes
  {res == pool_walk_prepend(Nil{}, res) : M.PoolWalkRes}

def pool_walk_prepend_nil(res):
  match res:
    case M.PWalk{st, bs1}:
      {==}

law prefix_skip_add:
  for prefix: List<&2, M.PoolBlock>
  for +ch: Nat
  for +chash: Nat
  for +tail: List<&2, M.PoolBlock>
  for +total_depth: Nat
  for +inc: M.PoolBlock
  for hcp: {M.chain_contiguous(prefix, ch, chash) == True{} : Bool}
  for hgt: {Nat.is_lt(M.chain_tip_height(prefix, ch), M.pb_height(inc)) == True{} : Bool}
  {M.pool_add_go(List.append(&2, M.PoolBlock, prefix, tail), ch, chash, total_depth, inc) ==
   pool_walk_prepend(prefix, M.pool_add_go(tail, M.chain_tip_height(prefix, ch), M.chain_tip_hash(prefix, chash), total_depth, inc)) : M.PoolWalkRes}

def prefix_skip_add(prefix, ch, chash, tail, total_depth, inc, hcp, hgt):
  match prefix:
    case Nil{}:
      pool_walk_prepend_nil(M.pool_add_go(tail, ch, chash, total_depth, inc))
    case M.PBlock{+bh, +bhash, +bprev, +bemb, +bch, +bbt, +bpn, +bbp, +bma} <> +rest:
      +b = {M.PBlock{bh, bhash, bprev, bemb, bch, bbt, bpn, bbp, bma} : M.PoolBlock}
      and_k(Bool.and(Nat.is_eq(bh, 1n+ch), Nat.is_eq(bprev, chash)),
        M.chain_contiguous(rest, bh, bhash),
        {M.pool_add_go(b <> List.append(&2, M.PoolBlock, rest, tail), ch, chash, total_depth, inc) ==
         pool_walk_prepend(b <> rest, M.pool_add_go(tail, M.chain_tip_height(rest, bh), M.chain_tip_hash(rest, bhash), total_depth, inc)) : M.PoolWalkRes},
        hcp)(_ => h_rest =>
          dup_k(Bool, M.chain_contiguous(rest, bh, bhash), True{},
            {M.pool_add_go(b <> List.append(&2, M.PoolBlock, rest, tail), ch, chash, total_depth, inc) ==
             pool_walk_prepend(b <> rest, M.pool_add_go(tail, M.chain_tip_height(rest, bh), M.chain_tip_hash(rest, bhash), total_depth, inc)) : M.PoolWalkRes},
            h_rest)(hr1 => hr2 =>
              dup_k(Bool, Nat.is_lt(M.chain_tip_height(rest, bh), M.pb_height(inc)), True{},
                {M.pool_add_go(b <> List.append(&2, M.PoolBlock, rest, tail), ch, chash, total_depth, inc) ==
                 pool_walk_prepend(b <> rest, M.pool_add_go(tail, M.chain_tip_height(rest, bh), M.chain_tip_hash(rest, bhash), total_depth, inc)) : M.PoolWalkRes},
                hgt)(hg1 => hg2 =>
                  h_bh_lt_inc = Arith.nat_le_trans_lt(bh, M.chain_tip_height(rest, bh), M.pb_height(inc),
                    chain_tip_height_ge_base(rest, bh, bhash, hr1), hg1)
                  h_ne = nat_eq_false_of_gt(M.pb_height(inc), bh, h_bh_lt_inc)
                  %sym_f(Nat.is_eq(M.pb_height(inc), bh), h_ne) :
                    {M.pool_add_step(_, chash, b, List.append(&2, M.PoolBlock, rest, tail), inc,
                       M.pool_add_go(List.append(&2, M.PoolBlock, rest, tail), bh, bhash, total_depth, inc)) ==
                     pool_walk_prepend(b <> rest, M.pool_add_go(tail, M.chain_tip_height(rest, bh), M.chain_tip_hash(rest, bhash), total_depth, inc)) : M.PoolWalkRes}
                  Equal.trans(M.PoolWalkRes,
                    M.pool_walk_cons(b, M.pool_add_go(List.append(&2, M.PoolBlock, rest, tail), bh, bhash, total_depth, inc)),
                    M.pool_walk_cons(b, pool_walk_prepend(rest, M.pool_add_go(tail, M.chain_tip_height(rest, bh), M.chain_tip_hash(rest, bhash), total_depth, inc))),
                    pool_walk_prepend(b <> rest, M.pool_add_go(tail, M.chain_tip_height(rest, bh), M.chain_tip_hash(rest, bhash), total_depth, inc)),
                    cong(M.PoolWalkRes, M.PoolWalkRes,
                      M.pool_add_go(List.append(&2, M.PoolBlock, rest, tail), bh, bhash, total_depth, inc),
                      pool_walk_prepend(rest, M.pool_add_go(tail, M.chain_tip_height(rest, bh), M.chain_tip_hash(rest, bhash), total_depth, inc)),
                      r => M.pool_walk_cons(b, r),
                      prefix_skip_add(rest, bh, bhash, tail, total_depth, inc, hr2, hg2)),
                    pool_walk_cons_prepend(b, rest, M.pool_add_go(tail, M.chain_tip_height(rest, bh), M.chain_tip_hash(rest, bhash), total_depth, inc))))))

law prefix_skip_force_add:
  for prefix: List<&2, M.PoolBlock>
  for +ch: Nat
  for +chash: Nat
  for +tail: List<&2, M.PoolBlock>
  for +total_depth: Nat
  for +inc: M.PoolBlock
  for hcp: {M.chain_contiguous(prefix, ch, chash) == True{} : Bool}
  for hgt: {Nat.is_lt(M.chain_tip_height(prefix, ch), M.pb_height(inc)) == True{} : Bool}
  {M.pool_force_add_go(List.append(&2, M.PoolBlock, prefix, tail), ch, chash, total_depth, inc) ==
   pool_walk_prepend(prefix, M.pool_force_add_go(tail, M.chain_tip_height(prefix, ch), M.chain_tip_hash(prefix, chash), total_depth, inc)) : M.PoolWalkRes}

def prefix_skip_force_add(prefix, ch, chash, tail, total_depth, inc, hcp, hgt):
  match prefix:
    case Nil{}:
      pool_walk_prepend_nil(M.pool_force_add_go(tail, ch, chash, total_depth, inc))
    case M.PBlock{+bh, +bhash, +bprev, +bemb, +bch, +bbt, +bpn, +bbp, +bma} <> +rest:
      +b = {M.PBlock{bh, bhash, bprev, bemb, bch, bbt, bpn, bbp, bma} : M.PoolBlock}
      and_k(Bool.and(Nat.is_eq(bh, 1n+ch), Nat.is_eq(bprev, chash)),
        M.chain_contiguous(rest, bh, bhash),
        {M.pool_force_add_go(b <> List.append(&2, M.PoolBlock, rest, tail), ch, chash, total_depth, inc) ==
         pool_walk_prepend(b <> rest, M.pool_force_add_go(tail, M.chain_tip_height(rest, bh), M.chain_tip_hash(rest, bhash), total_depth, inc)) : M.PoolWalkRes},
        hcp)(_ => h_rest =>
          dup_k(Bool, M.chain_contiguous(rest, bh, bhash), True{},
            {M.pool_force_add_go(b <> List.append(&2, M.PoolBlock, rest, tail), ch, chash, total_depth, inc) ==
             pool_walk_prepend(b <> rest, M.pool_force_add_go(tail, M.chain_tip_height(rest, bh), M.chain_tip_hash(rest, bhash), total_depth, inc)) : M.PoolWalkRes},
            h_rest)(hr1 => hr2 =>
              dup_k(Bool, Nat.is_lt(M.chain_tip_height(rest, bh), M.pb_height(inc)), True{},
                {M.pool_force_add_go(b <> List.append(&2, M.PoolBlock, rest, tail), ch, chash, total_depth, inc) ==
                 pool_walk_prepend(b <> rest, M.pool_force_add_go(tail, M.chain_tip_height(rest, bh), M.chain_tip_hash(rest, bhash), total_depth, inc)) : M.PoolWalkRes},
                hgt)(hg1 => hg2 =>
                  h_bh_lt_inc = Arith.nat_le_trans_lt(bh, M.chain_tip_height(rest, bh), M.pb_height(inc),
                    chain_tip_height_ge_base(rest, bh, bhash, hr1), hg1)
                  h_ne = nat_eq_false_of_gt(M.pb_height(inc), bh, h_bh_lt_inc)
                  %sym_f(Nat.is_eq(M.pb_height(inc), bh), h_ne) :
                    {M.pool_force_step(_, chash, b, List.append(&2, M.PoolBlock, rest, tail), inc,
                       M.pool_force_add_go(List.append(&2, M.PoolBlock, rest, tail), bh, bhash, total_depth, inc)) ==
                     pool_walk_prepend(b <> rest, M.pool_force_add_go(tail, M.chain_tip_height(rest, bh), M.chain_tip_hash(rest, bhash), total_depth, inc)) : M.PoolWalkRes}
                  Equal.trans(M.PoolWalkRes,
                    M.pool_walk_cons(b, M.pool_force_add_go(List.append(&2, M.PoolBlock, rest, tail), bh, bhash, total_depth, inc)),
                    M.pool_walk_cons(b, pool_walk_prepend(rest, M.pool_force_add_go(tail, M.chain_tip_height(rest, bh), M.chain_tip_hash(rest, bhash), total_depth, inc))),
                    pool_walk_prepend(b <> rest, M.pool_force_add_go(tail, M.chain_tip_height(rest, bh), M.chain_tip_hash(rest, bhash), total_depth, inc)),
                    cong(M.PoolWalkRes, M.PoolWalkRes,
                      M.pool_force_add_go(List.append(&2, M.PoolBlock, rest, tail), bh, bhash, total_depth, inc),
                      pool_walk_prepend(rest, M.pool_force_add_go(tail, M.chain_tip_height(rest, bh), M.chain_tip_hash(rest, bhash), total_depth, inc)),
                      r => M.pool_walk_cons(b, r),
                      prefix_skip_force_add(rest, bh, bhash, tail, total_depth, inc, hr2, hg2)),
                    pool_walk_cons_prepend(b, rest, M.pool_force_add_go(tail, M.chain_tip_height(rest, bh), M.chain_tip_hash(rest, bhash), total_depth, inc))))))

law prefix_skip_get_by_height:
  for prefix: List<&2, M.PoolBlock>
  for +ch: Nat
  for +chash: Nat
  for +tail: List<&2, M.PoolBlock>
  for +target_h: Nat
  for hcp: {M.chain_contiguous(prefix, ch, chash) == True{} : Bool}
  for hgt: {Nat.is_lt(M.chain_tip_height(prefix, ch), target_h) == True{} : Bool}
  {M.blocks_get_by_height(List.append(&2, M.PoolBlock, prefix, tail), target_h) ==
   M.blocks_get_by_height(tail, target_h) : Maybe<&2, M.PoolBlock>}

def prefix_skip_get_by_height(prefix, ch, chash, tail, target_h, hcp, hgt):
  match prefix:
    case Nil{}:
      {==}
    case M.PBlock{+bh, +bhash, +bprev, +bemb, +bch, +bbt, +bpn, +bbp, +bma} <> +rest:
      +b = {M.PBlock{bh, bhash, bprev, bemb, bch, bbt, bpn, bbp, bma} : M.PoolBlock}
      and_k(Bool.and(Nat.is_eq(bh, 1n+ch), Nat.is_eq(bprev, chash)),
        M.chain_contiguous(rest, bh, bhash),
        {M.blocks_get_by_height(b <> List.append(&2, M.PoolBlock, rest, tail), target_h) ==
         M.blocks_get_by_height(tail, target_h) : Maybe<&2, M.PoolBlock>}, hcp)(_ => h_rest =>
          dup_k(Bool, M.chain_contiguous(rest, bh, bhash), True{},
            {M.blocks_get_by_height(b <> List.append(&2, M.PoolBlock, rest, tail), target_h) ==
             M.blocks_get_by_height(tail, target_h) : Maybe<&2, M.PoolBlock>}, h_rest)(hr1 => hr2 =>
              dup_k(Bool, Nat.is_lt(M.chain_tip_height(rest, bh), target_h), True{},
                {M.blocks_get_by_height(b <> List.append(&2, M.PoolBlock, rest, tail), target_h) ==
                 M.blocks_get_by_height(tail, target_h) : Maybe<&2, M.PoolBlock>}, hgt)(hg1 => hg2 =>
                  h_bh_lt = Arith.nat_le_trans_lt(bh, M.chain_tip_height(rest, bh), target_h,
                    chain_tip_height_ge_base(rest, bh, bhash, hr1), hg1)
                  h_ne = nat_eq_false_of_lt(bh, target_h, h_bh_lt)
                  %sym_f(Nat.is_eq(bh, target_h), h_ne) :
                    {M.pick_maybe_pb(_, b, M.blocks_get_by_height(List.append(&2, M.PoolBlock, rest, tail), target_h)) ==
                     M.blocks_get_by_height(tail, target_h) : Maybe<&2, M.PoolBlock>}
                  prefix_skip_get_by_height(rest, bh, bhash, tail, target_h, hr2, hg2))))

law replay_higher_contiguous:
  for higher: List<&2, M.PoolBlock>
  for +prev_h: Nat
  for +prev_hash: Nat
  for hc: {M.chain_contiguous(higher, prev_h, prev_hash) == True{} : Bool}
  {M.replay_higher_blocks(higher, prev_h, prev_hash) == higher : List<&2, M.PoolBlock>}

def replay_higher_contiguous(higher, prev_h, prev_hash, hc):
  match higher:
    case Nil{}:
      {==}
    case M.PBlock{+bh, +bhash, +bprev, +bemb, +bch, +bbt, +bpn, +bbp, +bma} <> +rest:
      +b = {M.PBlock{bh, bhash, bprev, bemb, bch, bbt, bpn, bbp, bma} : M.PoolBlock}
      and_k(Bool.and(Nat.is_eq(bh, 1n+prev_h), Nat.is_eq(bprev, prev_hash)),
        M.chain_contiguous(rest, bh, bhash),
        {M.replay_higher_blocks(b <> rest, prev_h, prev_hash) == b <> rest : List<&2, M.PoolBlock>}, hc)(h_hd => h_tl =>
          %sym_t(Bool.and(Nat.is_eq(bh, 1n+prev_h), Nat.is_eq(bprev, prev_hash)), h_hd) :
            {M.replay_higher_step(_, b, M.replay_higher_blocks(rest, bh, bhash)) == b <> rest : List<&2, M.PoolBlock>}
          cong(List<&2, M.PoolBlock>, List<&2, M.PoolBlock>,
            M.replay_higher_blocks(rest, bh, bhash), rest, tl => b <> tl,
            replay_higher_contiguous(rest, bh, bhash, h_tl)))

# Law 6: pool_embedded_changes_hash_immutable
law pool_can_replace_protected_false:
  for +existing: M.PoolBlock
  for incoming: M.PoolBlock
  for hprot: {M.pool_embedded_is_protected(M.pb_is_embedded(existing), M.pb_changes_hash(existing)) == True{} : Bool}
  {M.pool_can_replace_fork(existing, incoming) == False{} : Bool}

def pool_can_replace_protected_false(existing, incoming, hprot):
  %sym_t(M.pool_embedded_is_protected(M.pb_is_embedded(existing), M.pb_changes_hash(existing)), hprot) :
    {M.pool_can_replace_fork_go(_, existing, incoming) == False{} : Bool}
  {==}

law pool_add_tail_protected_reject:
  for +existing: M.PoolBlock
  for +higher: List<&2, M.PoolBlock>
  for +incoming: M.PoolBlock
  for +tip_h: Nat
  for +tip_hash: Nat
  for +td: Nat
  for hsame_h: {Nat.is_eq(M.pb_height(incoming), M.pb_height(existing)) == True{} : Bool}
  for hprev: {Nat.is_eq(M.pb_prev_hash(incoming), tip_hash) == True{} : Bool}
  for hne: {Nat.is_eq(M.pb_hash(incoming), M.pb_hash(existing)) == False{} : Bool}
  for hprot: {M.pool_embedded_is_protected(M.pb_is_embedded(existing), M.pb_changes_hash(existing)) == True{} : Bool}
  {M.pool_add_go(existing <> higher, tip_h, tip_hash, td, incoming) ==
   M.PWalk{M.PoolRejectedFork{}, existing <> higher} : M.PoolWalkRes}

def pool_add_tail_protected_reject(existing, higher, incoming, tip_h, tip_hash, td, hsame_h, hprev, hne, hprot):
  %sym_t(Nat.is_eq(M.pb_height(incoming), M.pb_height(existing)), hsame_h) :
    {M.pool_add_step(_, tip_hash, existing, higher, incoming,
       M.pool_add_go(higher, M.pb_height(existing), M.pb_hash(existing), td, incoming)) ==
     M.PWalk{M.PoolRejectedFork{}, existing <> higher} : M.PoolWalkRes}
  %sym_t(Nat.is_eq(M.pb_prev_hash(incoming), tip_hash), hprev) :
    {M.pool_add_at_height(_, existing, higher, incoming) ==
     M.PWalk{M.PoolRejectedFork{}, existing <> higher} : M.PoolWalkRes}
  %sym_f(Nat.is_eq(M.pb_hash(incoming), M.pb_hash(existing)), hne) :
    {M.pool_add_same_hash_step(_, existing, higher, incoming) ==
     M.PWalk{M.PoolRejectedFork{}, existing <> higher} : M.PoolWalkRes}
  %sym_t(M.pool_embedded_is_protected(M.pb_is_embedded(existing), M.pb_changes_hash(existing)), hprot) :
    {M.pool_add_replace_step(M.pool_can_replace_fork_go(_, existing, incoming), existing, higher, incoming) ==
     M.PWalk{M.PoolRejectedFork{}, existing <> higher} : M.PoolWalkRes}
  {==}

def Laws.pool_embedded_changes_hash_immutable(ch, chash, prefix, existing, higher, incoming, hemb, hnz):
  hprot = Arith.bool_and_intro(M.pb_is_embedded(existing), Nat.is_gt(M.pb_changes_hash(existing), 0n), hemb, hnz)
  dup_k(Bool, M.pool_embedded_is_protected(M.pb_is_embedded(existing), M.pb_changes_hash(existing)), True{},
    {M.pool_can_replace_fork(existing, incoming) == False{} : Bool}
    & ({M.chain_contiguous(prefix, ch, chash) == True{} : Bool} ->
       {M.pb_height(existing) == 1n+M.chain_tip_height(prefix, ch) : Nat} ->
       {M.pb_height(incoming) == M.pb_height(existing) : Nat} ->
       {M.pb_prev_hash(incoming) == M.chain_tip_hash(prefix, chash) : Nat} ->
       {Nat.is_eq(M.pb_hash(incoming), M.pb_hash(existing)) == False{} : Bool} ->
       {M.pool_add(
          M.APool{ch, chash, List.append(&2, M.PoolBlock, prefix, existing <> higher)},
          incoming) ==
        M.PAddRes{
          M.PoolRejectedFork{},
          M.APool{ch, chash, List.append(&2, M.PoolBlock, prefix, existing <> higher)}} : M.PoolAddRes}),
    hprot)(hp1 => hp2 =>
      (pool_can_replace_protected_false(existing, incoming, hp1),
       hcp => heh => hih => hip => hne =>
          +bs = List.append(&2, M.PoolBlock, prefix, existing <> higher)
          +td = List.length(&2, M.PoolBlock, bs)
          +tip_h = M.chain_tip_height(prefix, ch)
          +tip_hash = M.chain_tip_hash(prefix, chash)
          dup_k(Nat, M.pb_height(incoming), M.pb_height(existing),
            {M.pool_finish_walk(ch, chash, M.pool_add_go(bs, ch, chash, td, incoming)) ==
             M.PAddRes{M.PoolRejectedFork{}, M.APool{ch, chash, bs}} : M.PoolAddRes}, hih)(hi1 => hi2 =>
              hgt = Equal.trans(Bool, Nat.is_lt(tip_h, M.pb_height(incoming)), Nat.is_lt(tip_h, 1n+tip_h), True{},
                cong(Nat, Bool, M.pb_height(incoming), 1n+tip_h, x => Nat.is_lt(tip_h, x),
                  Equal.trans(Nat, M.pb_height(incoming), M.pb_height(existing), 1n+tip_h, hi1, heh)),
                Arith.nat_lt_succ_self(tip_h))
              e_skip = prefix_skip_add(prefix, ch, chash, existing <> higher, td, incoming, hcp, hgt)
              e_same_h = Equal.trans(Bool, Nat.is_eq(M.pb_height(incoming), M.pb_height(existing)),
                Nat.is_eq(M.pb_height(existing), M.pb_height(existing)), True{},
                cong(Nat, Bool, M.pb_height(incoming), M.pb_height(existing), x => Nat.is_eq(x, M.pb_height(existing)), hi2),
                Arith.nat_eq_refl(M.pb_height(existing)))
              e_prev_ok = Equal.trans(Bool, Nat.is_eq(M.pb_prev_hash(incoming), tip_hash), Nat.is_eq(tip_hash, tip_hash), True{},
                cong(Nat, Bool, M.pb_prev_hash(incoming), tip_hash, x => Nat.is_eq(x, tip_hash), hip),
                Arith.nat_eq_refl(tip_hash))
              e_tail = pool_add_tail_protected_reject(existing, higher, incoming, tip_h, tip_hash, td, e_same_h, e_prev_ok, hne, hp2)
              e_walk = Equal.trans(M.PoolWalkRes,
                M.pool_add_go(bs, ch, chash, td, incoming),
                pool_walk_prepend(prefix, M.pool_add_go(existing <> higher, tip_h, tip_hash, td, incoming)),
                M.PWalk{M.PoolRejectedFork{}, bs},
                e_skip,
                cong(M.PoolWalkRes, M.PoolWalkRes,
                  M.pool_add_go(existing <> higher, tip_h, tip_hash, td, incoming),
                  M.PWalk{M.PoolRejectedFork{}, existing <> higher},
                  r => pool_walk_prepend(prefix, r), e_tail))
              cong(M.PoolWalkRes, M.PoolAddRes,
                M.pool_add_go(bs, ch, chash, td, incoming),
                M.PWalk{M.PoolRejectedFork{}, bs},
                r => M.pool_finish_walk(ch, chash, r), e_walk))))

# Law 7: force_add_replaces_unequal_bytes_and_replays_higher
law pool_force_tail_replace:
  for +existing: M.PoolBlock
  for +higher: List<&2, M.PoolBlock>
  for +incoming: M.PoolBlock
  for +tip_h: Nat
  for +tip_hash: Nat
  for +td: Nat
  for hsame_h: {Nat.is_eq(M.pb_height(incoming), M.pb_height(existing)) == True{} : Bool}
  for hprev: {Nat.is_eq(M.pb_prev_hash(incoming), tip_hash) == True{} : Bool}
  for hsame_hash: {Nat.is_eq(M.pb_hash(incoming), M.pb_hash(existing)) == True{} : Bool}
  for hneq: {Nat.is_eq(M.pb_bytes_tag(incoming), M.pb_bytes_tag(existing)) == False{} : Bool}
  for hrep: {M.replay_higher_blocks(higher, M.pb_height(incoming), M.pb_hash(incoming)) == higher : List<&2, M.PoolBlock>}
  {M.pool_force_add_go(existing <> higher, tip_h, tip_hash, td, incoming) ==
   M.PWalk{M.PoolReplaced{}, incoming <> higher} : M.PoolWalkRes}

def pool_force_tail_replace(existing, higher, incoming, tip_h, tip_hash, td, hsame_h, hprev, hsame_hash, hneq, hrep):
  %sym_t(Nat.is_eq(M.pb_height(incoming), M.pb_height(existing)), hsame_h) :
    {M.pool_force_step(_, tip_hash, existing, higher, incoming,
       M.pool_force_add_go(higher, M.pb_height(existing), M.pb_hash(existing), td, incoming)) ==
     M.PWalk{M.PoolReplaced{}, incoming <> higher} : M.PoolWalkRes}
  %sym_t(Nat.is_eq(M.pb_prev_hash(incoming), tip_hash), hprev) :
    {M.pool_force_at_height(_, existing, higher, incoming) ==
     M.PWalk{M.PoolReplaced{}, incoming <> higher} : M.PoolWalkRes}
  %sym_t(Nat.is_eq(M.pb_hash(incoming), M.pb_hash(existing)), hsame_hash) :
    {M.pool_force_same_hash_step(_, existing, higher, incoming) ==
     M.PWalk{M.PoolReplaced{}, incoming <> higher} : M.PoolWalkRes}
  %sym_f(Nat.is_eq(M.pb_bytes_tag(incoming), M.pb_bytes_tag(existing)), hneq) :
    {M.pool_force_same_bytes_step(_, existing, higher, incoming) ==
     M.PWalk{M.PoolReplaced{}, incoming <> higher} : M.PoolWalkRes}
  cong(List<&2, M.PoolBlock>, M.PoolWalkRes,
    M.replay_higher_blocks(higher, M.pb_height(incoming), M.pb_hash(incoming)), higher,
    tl => M.PWalk{M.PoolReplaced{}, incoming <> tl}, hrep)

law blocks_get_head_same_h:
  for +incoming: M.PoolBlock
  for higher: List<&2, M.PoolBlock>
  for +target_h: Nat
  for hsame: {M.pb_height(incoming) == target_h : Nat}
  {M.blocks_get_by_height(incoming <> higher, target_h) == Some{incoming} : Maybe<&2, M.PoolBlock>}

def blocks_get_head_same_h(incoming, higher, target_h, hsame):
  e_heq = Equal.trans(Bool, Nat.is_eq(M.pb_height(incoming), target_h), Nat.is_eq(target_h, target_h), True{},
    cong(Nat, Bool, M.pb_height(incoming), target_h, x => Nat.is_eq(x, target_h), hsame),
    Arith.nat_eq_refl(target_h))
  %sym_t(Nat.is_eq(M.pb_height(incoming), target_h), e_heq) :
    {M.pick_maybe_pb(_, incoming, M.blocks_get_by_height(higher, target_h)) == Some{incoming} : Maybe<&2, M.PoolBlock>}
  {==}

def Laws.force_add_replaces_unequal_bytes_and_replays_higher(ch, chash, prefix, existing, higher, incoming, hcp, heh, hep, hch, hih, hip, hihash, hneq):
  +bs = List.append(&2, M.PoolBlock, prefix, existing <> higher)
  +bs_out = List.append(&2, M.PoolBlock, prefix, incoming <> higher)
  +td = List.length(&2, M.PoolBlock, bs)
  +tip_h = M.chain_tip_height(prefix, ch)
  +tip_hash = M.chain_tip_hash(prefix, chash)
  dup_k(Bool, M.chain_contiguous(prefix, ch, chash), True{},
    {M.pool_force_add(M.APool{ch, chash, bs}, incoming) == M.PAddRes{M.PoolReplaced{}, M.APool{ch, chash, bs_out}} : M.PoolAddRes}
    & {M.pool_get_by_height(M.padd_pool(M.pool_force_add(M.APool{ch, chash, bs}, incoming)), M.pb_height(existing)) == Some{incoming} : Maybe<&2, M.PoolBlock>},
    hcp)(hcp1 => hcp2 =>
      dup_k(Nat, M.pb_height(existing), 1n+tip_h,
        {M.pool_force_add(M.APool{ch, chash, bs}, incoming) == M.PAddRes{M.PoolReplaced{}, M.APool{ch, chash, bs_out}} : M.PoolAddRes}
        & {M.pool_get_by_height(M.padd_pool(M.pool_force_add(M.APool{ch, chash, bs}, incoming)), M.pb_height(existing)) == Some{incoming} : Maybe<&2, M.PoolBlock>},
        heh)(heh1 => heh2 =>
          dup_k(Nat, M.pb_height(incoming), M.pb_height(existing),
            {M.pool_force_add(M.APool{ch, chash, bs}, incoming) == M.PAddRes{M.PoolReplaced{}, M.APool{ch, chash, bs_out}} : M.PoolAddRes}
            & {M.pool_get_by_height(M.padd_pool(M.pool_force_add(M.APool{ch, chash, bs}, incoming)), M.pb_height(existing)) == Some{incoming} : Maybe<&2, M.PoolBlock>},
            hih)(hih1 => hih2 =>
              dup_k(Nat, M.pb_height(incoming), M.pb_height(existing),
                {M.pool_force_add(M.APool{ch, chash, bs}, incoming) == M.PAddRes{M.PoolReplaced{}, M.APool{ch, chash, bs_out}} : M.PoolAddRes}
                & {M.pool_get_by_height(M.padd_pool(M.pool_force_add(M.APool{ch, chash, bs}, incoming)), M.pb_height(existing)) == Some{incoming} : Maybe<&2, M.PoolBlock>},
                hih1)(hi_a => hi_b =>
                  dup_k(Nat, M.pb_height(incoming), M.pb_height(existing),
                    {M.pool_force_add(M.APool{ch, chash, bs}, incoming) == M.PAddRes{M.PoolReplaced{}, M.APool{ch, chash, bs_out}} : M.PoolAddRes}
                    & {M.pool_get_by_height(M.padd_pool(M.pool_force_add(M.APool{ch, chash, bs}, incoming)), M.pb_height(existing)) == Some{incoming} : Maybe<&2, M.PoolBlock>},
                    hih2)(hi_c => hi_d =>
                  dup_k(Nat, M.pb_hash(incoming), M.pb_hash(existing),
                    {M.pool_force_add(M.APool{ch, chash, bs}, incoming) == M.PAddRes{M.PoolReplaced{}, M.APool{ch, chash, bs_out}} : M.PoolAddRes}
                    & {M.pool_get_by_height(M.padd_pool(M.pool_force_add(M.APool{ch, chash, bs}, incoming)), M.pb_height(existing)) == Some{incoming} : Maybe<&2, M.PoolBlock>},
                    hihash)(hha => hhb =>
                      hgt_inc = Equal.trans(Bool, Nat.is_lt(tip_h, M.pb_height(incoming)), Nat.is_lt(tip_h, 1n+tip_h), True{},
                        cong(Nat, Bool, M.pb_height(incoming), 1n+tip_h, x => Nat.is_lt(tip_h, x),
                          Equal.trans(Nat, M.pb_height(incoming), M.pb_height(existing), 1n+tip_h, hi_a, heh1)),
                        Arith.nat_lt_succ_self(tip_h))
                      e_skip = prefix_skip_force_add(prefix, ch, chash, existing <> higher, td, incoming, hcp1, hgt_inc)
                      e_same_h = Equal.trans(Bool, Nat.is_eq(M.pb_height(incoming), M.pb_height(existing)),
                        Nat.is_eq(M.pb_height(existing), M.pb_height(existing)), True{},
                        cong(Nat, Bool, M.pb_height(incoming), M.pb_height(existing), x => Nat.is_eq(x, M.pb_height(existing)), hi_b),
                        Arith.nat_eq_refl(M.pb_height(existing)))
                      e_prev_ok = Equal.trans(Bool, Nat.is_eq(M.pb_prev_hash(incoming), tip_hash), Nat.is_eq(tip_hash, tip_hash), True{},
                        cong(Nat, Bool, M.pb_prev_hash(incoming), tip_hash, x => Nat.is_eq(x, tip_hash),
                          Equal.trans(Nat, M.pb_prev_hash(incoming), M.pb_prev_hash(existing), tip_hash, hip, hep)),
                        Arith.nat_eq_refl(tip_hash))
                      e_same_hash = Equal.trans(Bool, Nat.is_eq(M.pb_hash(incoming), M.pb_hash(existing)),
                        Nat.is_eq(M.pb_hash(existing), M.pb_hash(existing)), True{},
                        cong(Nat, Bool, M.pb_hash(incoming), M.pb_hash(existing), x => Nat.is_eq(x, M.pb_hash(existing)), hha),
                        Arith.nat_eq_refl(M.pb_hash(existing)))
                      # replay_higher_blocks(higher, pb_height(incoming), pb_hash(incoming)) == higher
                      e_rep = Equal.trans(List<&2, M.PoolBlock>,
                        M.replay_higher_blocks(higher, M.pb_height(incoming), M.pb_hash(incoming)),
                        M.replay_higher_blocks(higher, M.pb_height(existing), M.pb_hash(existing)),
                        higher,
                        Equal.trans(List<&2, M.PoolBlock>,
                          M.replay_higher_blocks(higher, M.pb_height(incoming), M.pb_hash(incoming)),
                          M.replay_higher_blocks(higher, M.pb_height(existing), M.pb_hash(incoming)),
                          M.replay_higher_blocks(higher, M.pb_height(existing), M.pb_hash(existing)),
                          cong(Nat, List<&2, M.PoolBlock>, M.pb_height(incoming), M.pb_height(existing),
                            x => M.replay_higher_blocks(higher, x, M.pb_hash(incoming)), hi_c),
                          cong(Nat, List<&2, M.PoolBlock>, M.pb_hash(incoming), M.pb_hash(existing),
                            x => M.replay_higher_blocks(higher, M.pb_height(existing), x), hhb)),
                        replay_higher_contiguous(higher, M.pb_height(existing), M.pb_hash(existing), hch))
                      e_tail = pool_force_tail_replace(existing, higher, incoming, tip_h, tip_hash, td, e_same_h, e_prev_ok, e_same_hash, hneq, e_rep)
                      e_res = cong(M.PoolWalkRes, M.PoolAddRes,
                        M.pool_force_add_go(bs, ch, chash, td, incoming),
                        M.PWalk{M.PoolReplaced{}, bs_out},
                        r => M.pool_finish_walk(ch, chash, r),
                        Equal.trans(M.PoolWalkRes,
                          M.pool_force_add_go(bs, ch, chash, td, incoming),
                          pool_walk_prepend(prefix, M.pool_force_add_go(existing <> higher, tip_h, tip_hash, td, incoming)),
                          M.PWalk{M.PoolReplaced{}, bs_out},
                          e_skip,
                          cong(M.PoolWalkRes, M.PoolWalkRes,
                            M.pool_force_add_go(existing <> higher, tip_h, tip_hash, td, incoming),
                            M.PWalk{M.PoolReplaced{}, incoming <> higher},
                            r => pool_walk_prepend(prefix, r), e_tail)))
                      dup_k(M.PoolAddRes,
                        M.pool_force_add(M.APool{ch, chash, bs}, incoming),
                        M.PAddRes{M.PoolReplaced{}, M.APool{ch, chash, bs_out}},
                        {M.pool_force_add(M.APool{ch, chash, bs}, incoming) == M.PAddRes{M.PoolReplaced{}, M.APool{ch, chash, bs_out}} : M.PoolAddRes}
                        & {M.pool_get_by_height(M.padd_pool(M.pool_force_add(M.APool{ch, chash, bs}, incoming)), M.pb_height(existing)) == Some{incoming} : Maybe<&2, M.PoolBlock>},
                        e_res)(er1 => er2 =>
                          hgt_ex = Equal.trans(Bool, Nat.is_lt(tip_h, M.pb_height(existing)), Nat.is_lt(tip_h, 1n+tip_h), True{},
                            cong(Nat, Bool, M.pb_height(existing), 1n+tip_h, x => Nat.is_lt(tip_h, x), heh2),
                            Arith.nat_lt_succ_self(tip_h))
                          e_get1 = cong(M.PoolAddRes, Maybe<&2, M.PoolBlock>,
                            M.pool_force_add(M.APool{ch, chash, bs}, incoming),
                            M.PAddRes{M.PoolReplaced{}, M.APool{ch, chash, bs_out}},
                            r => M.pool_get_by_height(M.padd_pool(r), M.pb_height(existing)), er2)
                          e_get2 = prefix_skip_get_by_height(prefix, ch, chash, incoming <> higher, M.pb_height(existing), hcp2, hgt_ex)
                          e_get3 = blocks_get_head_same_h(incoming, higher, M.pb_height(existing), hi_d)
                          e_get = Equal.trans(Maybe<&2, M.PoolBlock>,
                            M.pool_get_by_height(M.padd_pool(M.pool_force_add(M.APool{ch, chash, bs}, incoming)), M.pb_height(existing)),
                            M.blocks_get_by_height(incoming <> higher, M.pb_height(existing)),
                            Some{incoming},
                            Equal.trans(Maybe<&2, M.PoolBlock>,
                              M.pool_get_by_height(M.padd_pool(M.pool_force_add(M.APool{ch, chash, bs}, incoming)), M.pb_height(existing)),
                              M.blocks_get_by_height(bs_out, M.pb_height(existing)),
                              M.blocks_get_by_height(incoming <> higher, M.pb_height(existing)),
                              e_get1, e_get2),
                            e_get3)
                          (er1, e_get))))))))

# Law 8: pool_fork_higher_ratio_replaces_and_truncates_higher
law fork_beats_of_gt:
  for incoming: M.PoolBlock
  for existing: M.PoolBlock
  for hgt_pri: {Nat.is_gt(Nat.mul(M.pb_price_num(incoming), M.pb_base(existing)),
                          Nat.mul(M.pb_price_num(existing), M.pb_base(incoming))) == True{} : Bool}
  {M.fork_beats(incoming, existing) == True{} : Bool}

def fork_beats_of_gt(incoming, existing, hgt_pri):
  match incoming existing:
    case M.PBlock{_, +hi, _, _, _, _, +pi, +bpi, _} M.PBlock{_, +he, _, _, _, _, +pe, +bpe, _}:
      ec = gt_to_cmp_gt(Nat.mul(pi, 1n+bpe), Nat.mul(pe, 1n+bpi), hgt_pri)
      %Equal.sym(Cmp, Nat.cmp(Nat.mul(pi, 1n+bpe), Nat.mul(pe, 1n+bpi)), GT{}, ec) :
        {M.fork_beats_cmp(_, hi, he) == True{} : Bool}
      {==}

law fork_beats_of_lt:
  for incoming: M.PoolBlock
  for existing: M.PoolBlock
  for hlt_pri: {Nat.is_lt(Nat.mul(M.pb_price_num(incoming), M.pb_base(existing)),
                          Nat.mul(M.pb_price_num(existing), M.pb_base(incoming))) == True{} : Bool}
  {M.fork_beats(incoming, existing) == False{} : Bool}

def fork_beats_of_lt(incoming, existing, hlt_pri):
  match incoming existing:
    case M.PBlock{_, +hi, _, _, _, _, +pi, +bpi, _} M.PBlock{_, +he, _, _, _, _, +pe, +bpe, _}:
      ec = lt_to_cmp_lt(Nat.mul(pi, 1n+bpe), Nat.mul(pe, 1n+bpi), hlt_pri)
      %Equal.sym(Cmp, Nat.cmp(Nat.mul(pi, 1n+bpe), Nat.mul(pe, 1n+bpi)), LT{}, ec) :
        {M.fork_beats_cmp(_, hi, he) == False{} : Bool}
      {==}

law pool_add_tail_user_replace:
  for +existing: M.PoolBlock
  for +higher: List<&2, M.PoolBlock>
  for +incoming: M.PoolBlock
  for +tip_h: Nat
  for +tip_hash: Nat
  for +td: Nat
  for hsame_h: {Nat.is_eq(M.pb_height(incoming), M.pb_height(existing)) == True{} : Bool}
  for hprev: {Nat.is_eq(M.pb_prev_hash(incoming), tip_hash) == True{} : Bool}
  for hne: {Nat.is_eq(M.pb_hash(incoming), M.pb_hash(existing)) == False{} : Bool}
  for husr: {M.pb_is_embedded(existing) == False{} : Bool}
  for hbeats: {M.fork_beats(incoming, existing) == True{} : Bool}
  {M.pool_add_go(existing <> higher, tip_h, tip_hash, td, incoming) ==
   M.PWalk{M.PoolReplaced{}, [incoming]} : M.PoolWalkRes}

def pool_add_tail_user_replace(existing, higher, incoming, tip_h, tip_hash, td, hsame_h, hprev, hne, husr, hbeats):
  %sym_t(Nat.is_eq(M.pb_height(incoming), M.pb_height(existing)), hsame_h) :
    {M.pool_add_step(_, tip_hash, existing, higher, incoming,
       M.pool_add_go(higher, M.pb_height(existing), M.pb_hash(existing), td, incoming)) ==
     M.PWalk{M.PoolReplaced{}, [incoming]} : M.PoolWalkRes}
  %sym_t(Nat.is_eq(M.pb_prev_hash(incoming), tip_hash), hprev) :
    {M.pool_add_at_height(_, existing, higher, incoming) ==
     M.PWalk{M.PoolReplaced{}, [incoming]} : M.PoolWalkRes}
  %sym_f(Nat.is_eq(M.pb_hash(incoming), M.pb_hash(existing)), hne) :
    {M.pool_add_same_hash_step(_, existing, higher, incoming) ==
     M.PWalk{M.PoolReplaced{}, [incoming]} : M.PoolWalkRes}
  %sym_f(M.pb_is_embedded(existing), husr) :
    {M.pool_add_replace_step(M.pool_can_replace_fork_go(M.pool_embedded_is_protected(_, M.pb_changes_hash(existing)), existing, incoming), existing, higher, incoming) ==
     M.PWalk{M.PoolReplaced{}, [incoming]} : M.PoolWalkRes}
  %sym_t(M.fork_beats(incoming, existing), hbeats) :
    {M.pool_add_replace_step(_, existing, higher, incoming) ==
     M.PWalk{M.PoolReplaced{}, [incoming]} : M.PoolWalkRes}
  {==}

law pool_add_tail_user_reject:
  for +existing: M.PoolBlock
  for +higher: List<&2, M.PoolBlock>
  for +incoming: M.PoolBlock
  for +tip_h: Nat
  for +tip_hash: Nat
  for +td: Nat
  for hsame_h: {Nat.is_eq(M.pb_height(incoming), M.pb_height(existing)) == True{} : Bool}
  for hprev: {Nat.is_eq(M.pb_prev_hash(incoming), tip_hash) == True{} : Bool}
  for hne: {Nat.is_eq(M.pb_hash(incoming), M.pb_hash(existing)) == False{} : Bool}
  for husr: {M.pb_is_embedded(existing) == False{} : Bool}
  for hloses: {M.fork_beats(incoming, existing) == False{} : Bool}
  {M.pool_add_go(existing <> higher, tip_h, tip_hash, td, incoming) ==
   M.PWalk{M.PoolRejectedFork{}, existing <> higher} : M.PoolWalkRes}

def pool_add_tail_user_reject(existing, higher, incoming, tip_h, tip_hash, td, hsame_h, hprev, hne, husr, hloses):
  %sym_t(Nat.is_eq(M.pb_height(incoming), M.pb_height(existing)), hsame_h) :
    {M.pool_add_step(_, tip_hash, existing, higher, incoming,
       M.pool_add_go(higher, M.pb_height(existing), M.pb_hash(existing), td, incoming)) ==
     M.PWalk{M.PoolRejectedFork{}, existing <> higher} : M.PoolWalkRes}
  %sym_t(Nat.is_eq(M.pb_prev_hash(incoming), tip_hash), hprev) :
    {M.pool_add_at_height(_, existing, higher, incoming) ==
     M.PWalk{M.PoolRejectedFork{}, existing <> higher} : M.PoolWalkRes}
  %sym_f(Nat.is_eq(M.pb_hash(incoming), M.pb_hash(existing)), hne) :
    {M.pool_add_same_hash_step(_, existing, higher, incoming) ==
     M.PWalk{M.PoolRejectedFork{}, existing <> higher} : M.PoolWalkRes}
  %sym_f(M.pb_is_embedded(existing), husr) :
    {M.pool_add_replace_step(M.pool_can_replace_fork_go(M.pool_embedded_is_protected(_, M.pb_changes_hash(existing)), existing, incoming), existing, higher, incoming) ==
     M.PWalk{M.PoolRejectedFork{}, existing <> higher} : M.PoolWalkRes}
  %sym_f(M.fork_beats(incoming, existing), hloses) :
    {M.pool_add_replace_step(_, existing, higher, incoming) ==
     M.PWalk{M.PoolRejectedFork{}, existing <> higher} : M.PoolWalkRes}
  {==}

def Laws.pool_fork_higher_ratio_replaces_and_truncates_higher(ch, chash, prefix, existing, higher, incoming, hcp, heh, hih, hip, hne, husr):
  +bs = List.append(&2, M.PoolBlock, prefix, existing <> higher)
  +td = List.length(&2, M.PoolBlock, bs)
  +tip_h = M.chain_tip_height(prefix, ch)
  +tip_hash = M.chain_tip_hash(prefix, chash)
  dup_k(Bool, M.chain_contiguous(prefix, ch, chash), True{},
    ({Nat.is_gt(Nat.mul(M.pb_price_num(incoming), M.pb_base(existing)),
                Nat.mul(M.pb_price_num(existing), M.pb_base(incoming))) == True{} : Bool} ->
     {M.pool_add(M.APool{ch, chash, bs}, incoming) ==
      M.PAddRes{M.PoolReplaced{}, M.APool{ch, chash, List.append(&2, M.PoolBlock, prefix, [incoming])}} : M.PoolAddRes})
    & ({Nat.is_lt(Nat.mul(M.pb_price_num(incoming), M.pb_base(existing)),
                  Nat.mul(M.pb_price_num(existing), M.pb_base(incoming))) == True{} : Bool} ->
       {M.pool_add(M.APool{ch, chash, bs}, incoming) ==
        M.PAddRes{M.PoolRejectedFork{}, M.APool{ch, chash, bs}} : M.PoolAddRes}),
    hcp)(hcp1 => hcp2 =>
      dup_k(Nat, M.pb_height(existing), 1n+tip_h,
        ({Nat.is_gt(Nat.mul(M.pb_price_num(incoming), M.pb_base(existing)),
                    Nat.mul(M.pb_price_num(existing), M.pb_base(incoming))) == True{} : Bool} ->
         {M.pool_add(M.APool{ch, chash, bs}, incoming) ==
          M.PAddRes{M.PoolReplaced{}, M.APool{ch, chash, List.append(&2, M.PoolBlock, prefix, [incoming])}} : M.PoolAddRes})
        & ({Nat.is_lt(Nat.mul(M.pb_price_num(incoming), M.pb_base(existing)),
                      Nat.mul(M.pb_price_num(existing), M.pb_base(incoming))) == True{} : Bool} ->
           {M.pool_add(M.APool{ch, chash, bs}, incoming) ==
            M.PAddRes{M.PoolRejectedFork{}, M.APool{ch, chash, bs}} : M.PoolAddRes}),
        heh)(heh1 => heh2 =>
          dup_k(Nat, M.pb_height(incoming), M.pb_height(existing),
            ({Nat.is_gt(Nat.mul(M.pb_price_num(incoming), M.pb_base(existing)),
                        Nat.mul(M.pb_price_num(existing), M.pb_base(incoming))) == True{} : Bool} ->
             {M.pool_add(M.APool{ch, chash, bs}, incoming) ==
              M.PAddRes{M.PoolReplaced{}, M.APool{ch, chash, List.append(&2, M.PoolBlock, prefix, [incoming])}} : M.PoolAddRes})
            & ({Nat.is_lt(Nat.mul(M.pb_price_num(incoming), M.pb_base(existing)),
                          Nat.mul(M.pb_price_num(existing), M.pb_base(incoming))) == True{} : Bool} ->
               {M.pool_add(M.APool{ch, chash, bs}, incoming) ==
                M.PAddRes{M.PoolRejectedFork{}, M.APool{ch, chash, bs}} : M.PoolAddRes}),
            hih)(hih1 => hih2 =>
              dup_k(Nat, M.pb_prev_hash(incoming), tip_hash,
                ({Nat.is_gt(Nat.mul(M.pb_price_num(incoming), M.pb_base(existing)),
                            Nat.mul(M.pb_price_num(existing), M.pb_base(incoming))) == True{} : Bool} ->
                 {M.pool_add(M.APool{ch, chash, bs}, incoming) ==
                  M.PAddRes{M.PoolReplaced{}, M.APool{ch, chash, List.append(&2, M.PoolBlock, prefix, [incoming])}} : M.PoolAddRes})
                & ({Nat.is_lt(Nat.mul(M.pb_price_num(incoming), M.pb_base(existing)),
                              Nat.mul(M.pb_price_num(existing), M.pb_base(incoming))) == True{} : Bool} ->
                   {M.pool_add(M.APool{ch, chash, bs}, incoming) ==
                    M.PAddRes{M.PoolRejectedFork{}, M.APool{ch, chash, bs}} : M.PoolAddRes}),
                hip)(hip1 => hip2 =>
                  dup_k(Bool, Nat.is_eq(M.pb_hash(incoming), M.pb_hash(existing)), False{},
                    ({Nat.is_gt(Nat.mul(M.pb_price_num(incoming), M.pb_base(existing)),
                                Nat.mul(M.pb_price_num(existing), M.pb_base(incoming))) == True{} : Bool} ->
                     {M.pool_add(M.APool{ch, chash, bs}, incoming) ==
                      M.PAddRes{M.PoolReplaced{}, M.APool{ch, chash, List.append(&2, M.PoolBlock, prefix, [incoming])}} : M.PoolAddRes})
                    & ({Nat.is_lt(Nat.mul(M.pb_price_num(incoming), M.pb_base(existing)),
                                  Nat.mul(M.pb_price_num(existing), M.pb_base(incoming))) == True{} : Bool} ->
                       {M.pool_add(M.APool{ch, chash, bs}, incoming) ==
                        M.PAddRes{M.PoolRejectedFork{}, M.APool{ch, chash, bs}} : M.PoolAddRes}),
                    hne)(hne1 => hne2 =>
                      dup_k(Bool, M.pb_is_embedded(existing), False{},
                        ({Nat.is_gt(Nat.mul(M.pb_price_num(incoming), M.pb_base(existing)),
                                    Nat.mul(M.pb_price_num(existing), M.pb_base(incoming))) == True{} : Bool} ->
                         {M.pool_add(M.APool{ch, chash, bs}, incoming) ==
                          M.PAddRes{M.PoolReplaced{}, M.APool{ch, chash, List.append(&2, M.PoolBlock, prefix, [incoming])}} : M.PoolAddRes})
                        & ({Nat.is_lt(Nat.mul(M.pb_price_num(incoming), M.pb_base(existing)),
                                      Nat.mul(M.pb_price_num(existing), M.pb_base(incoming))) == True{} : Bool} ->
                           {M.pool_add(M.APool{ch, chash, bs}, incoming) ==
                            M.PAddRes{M.PoolRejectedFork{}, M.APool{ch, chash, bs}} : M.PoolAddRes}),
                        husr)(hu1 => hu2 =>
                          (hgt_pri =>
                            dup_k(Nat, M.pb_height(incoming), M.pb_height(existing),
                              {M.pool_add(M.APool{ch, chash, bs}, incoming) ==
                               M.PAddRes{M.PoolReplaced{}, M.APool{ch, chash, List.append(&2, M.PoolBlock, prefix, [incoming])}} : M.PoolAddRes},
                              hih1)(hi_a => hi_b =>
                                hgt = Equal.trans(Bool, Nat.is_lt(tip_h, M.pb_height(incoming)), Nat.is_lt(tip_h, 1n+tip_h), True{},
                                  cong(Nat, Bool, M.pb_height(incoming), 1n+tip_h, x => Nat.is_lt(tip_h, x),
                                    Equal.trans(Nat, M.pb_height(incoming), M.pb_height(existing), 1n+tip_h, hi_a, heh1)),
                                  Arith.nat_lt_succ_self(tip_h))
                                e_skip = prefix_skip_add(prefix, ch, chash, existing <> higher, td, incoming, hcp1, hgt)
                                e_same_h = Equal.trans(Bool, Nat.is_eq(M.pb_height(incoming), M.pb_height(existing)),
                                  Nat.is_eq(M.pb_height(existing), M.pb_height(existing)), True{},
                                  cong(Nat, Bool, M.pb_height(incoming), M.pb_height(existing), x => Nat.is_eq(x, M.pb_height(existing)), hi_b),
                                  Arith.nat_eq_refl(M.pb_height(existing)))
                                e_prev_ok = Equal.trans(Bool, Nat.is_eq(M.pb_prev_hash(incoming), tip_hash), Nat.is_eq(tip_hash, tip_hash), True{},
                                  cong(Nat, Bool, M.pb_prev_hash(incoming), tip_hash, x => Nat.is_eq(x, tip_hash), hip1),
                                  Arith.nat_eq_refl(tip_hash))
                                e_beats = fork_beats_of_gt(incoming, existing, hgt_pri)
                                e_tail = pool_add_tail_user_replace(existing, higher, incoming, tip_h, tip_hash, td, e_same_h, e_prev_ok, hne1, hu1, e_beats)
                                cong(M.PoolWalkRes, M.PoolAddRes,
                                  M.pool_add_go(bs, ch, chash, td, incoming),
                                  M.PWalk{M.PoolReplaced{}, List.append(&2, M.PoolBlock, prefix, [incoming])},
                                  r => M.pool_finish_walk(ch, chash, r),
                                  Equal.trans(M.PoolWalkRes,
                                    M.pool_add_go(bs, ch, chash, td, incoming),
                                    pool_walk_prepend(prefix, M.pool_add_go(existing <> higher, tip_h, tip_hash, td, incoming)),
                                    M.PWalk{M.PoolReplaced{}, List.append(&2, M.PoolBlock, prefix, [incoming])},
                                    e_skip,
                                    cong(M.PoolWalkRes, M.PoolWalkRes,
                                      M.pool_add_go(existing <> higher, tip_h, tip_hash, td, incoming),
                                      M.PWalk{M.PoolReplaced{}, [incoming]},
                                      r => pool_walk_prepend(prefix, r), e_tail)))),
                           hlt_pri =>
                            dup_k(Nat, M.pb_height(incoming), M.pb_height(existing),
                              {M.pool_add(M.APool{ch, chash, bs}, incoming) ==
                               M.PAddRes{M.PoolRejectedFork{}, M.APool{ch, chash, bs}} : M.PoolAddRes},
                              hih2)(hi_a => hi_b =>
                                hgt = Equal.trans(Bool, Nat.is_lt(tip_h, M.pb_height(incoming)), Nat.is_lt(tip_h, 1n+tip_h), True{},
                                  cong(Nat, Bool, M.pb_height(incoming), 1n+tip_h, x => Nat.is_lt(tip_h, x),
                                    Equal.trans(Nat, M.pb_height(incoming), M.pb_height(existing), 1n+tip_h, hi_a, heh2)),
                                  Arith.nat_lt_succ_self(tip_h))
                                e_skip = prefix_skip_add(prefix, ch, chash, existing <> higher, td, incoming, hcp2, hgt)
                                e_same_h = Equal.trans(Bool, Nat.is_eq(M.pb_height(incoming), M.pb_height(existing)),
                                  Nat.is_eq(M.pb_height(existing), M.pb_height(existing)), True{},
                                  cong(Nat, Bool, M.pb_height(incoming), M.pb_height(existing), x => Nat.is_eq(x, M.pb_height(existing)), hi_b),
                                  Arith.nat_eq_refl(M.pb_height(existing)))
                                e_prev_ok = Equal.trans(Bool, Nat.is_eq(M.pb_prev_hash(incoming), tip_hash), Nat.is_eq(tip_hash, tip_hash), True{},
                                  cong(Nat, Bool, M.pb_prev_hash(incoming), tip_hash, x => Nat.is_eq(x, tip_hash), hip2),
                                  Arith.nat_eq_refl(tip_hash))
                                e_loses = fork_beats_of_lt(incoming, existing, hlt_pri)
                                e_tail = pool_add_tail_user_reject(existing, higher, incoming, tip_h, tip_hash, td, e_same_h, e_prev_ok, hne2, hu2, e_loses)
                                cong(M.PoolWalkRes, M.PoolAddRes,
                                  M.pool_add_go(bs, ch, chash, td, incoming),
                                  M.PWalk{M.PoolRejectedFork{}, bs},
                                  r => M.pool_finish_walk(ch, chash, r),
                                  Equal.trans(M.PoolWalkRes,
                                    M.pool_add_go(bs, ch, chash, td, incoming),
                                    pool_walk_prepend(prefix, M.pool_add_go(existing <> higher, tip_h, tip_hash, td, incoming)),
                                    M.PWalk{M.PoolRejectedFork{}, bs},
                                    e_skip,
                                    cong(M.PoolWalkRes, M.PoolWalkRes,
                                      M.pool_add_go(existing <> higher, tip_h, tip_hash, td, incoming),
                                      M.PWalk{M.PoolRejectedFork{}, existing <> higher},
                                      r => pool_walk_prepend(prefix, r), e_tail)))))))))))
