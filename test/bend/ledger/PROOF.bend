import Base
import ../common/arith.bend as Arith
import ./model.bend as M
import ./LAWS.bend as Laws

# Constructive proofs for all 17 Phase 4A + cross-cutting consensus laws in test/bend/ledger/LAWS.bend.
# Zero @unsafe, zero ?TODO, zero mutual recursion, strict left-to-right structural termination.

# =============================================================================
# Section 0: Shared Proof Combinators & Core Nat/Bool Lemmas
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

def sym_t(-a: Bool, e: {a == True{} : Bool}) -> {True{} == a : Bool}:
  Equal.sym(Bool, a, True{}, e)

def sym_f(-a: Bool, e: {a == False{} : Bool}) -> {False{} == a : Bool}:
  Equal.sym(Bool, a, False{}, e)

def cong(-A: Type, -B: Type, -a: A, -b: A, -f: A -> B, e: {a == b : A}) -> {f(a) == f(b) : B}:
  %e : {f(a) == f(_) : B}
  {==}

def pair_elim(-A: Type, -B: Type, -R: Type, p: A & B, k: A -> B -> R) -> R:
  match p:
    case (a, b):
      k(a, b)

def triple_elim(-A: Type, -B: Type, -C: Type, -R: Type, p: A & B & C, k: A -> B -> C -> R) -> R:
  pair_elim(A, B & C, R, p, a => bc => pair_elim(B, C, R, bc, b => c => k(a, b, c)))

def quad_elim(-A: Type, -B: Type, -C: Type, -D: Type, -R: Type, p: A & B & C & D, k: A -> B -> C -> D -> R) -> R:
  pair_elim(A, B & C & D, R, p, a => bcd => triple_elim(B, C, D, R, bcd, b => c => d => k(a, b, c, d)))

law bool_and_false_l:
  for a: Bool
  for b: Bool
  for ha: {a == False{} : Bool}
  {Bool.and(a, b) == False{} : Bool}

def bool_and_false_l(a, b, ha):
  match a:
    case True{}:
      Arith.absurd({Bool.and(True{}, b) == False{} : Bool}, Arith.bool_true_ne_false(ha))
    case False{}:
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

law nat_lt_of_le_neq:
  for a: Nat
  for b: Nat
  for hle: {Nat.is_le(a, b) == True{} : Bool}
  for hne: {Nat.is_eq(a, b) == False{} : Bool}
  {Nat.is_lt(a, b) == True{} : Bool}

def nat_lt_of_le_neq(a, b, hle, hne):
  match a b:
    case 0n 0n:
      Arith.absurd({False{} == True{} : Bool}, Arith.bool_true_ne_false(hne))
    case 0n 1n+bp:
      {==}
    case 1n+ap 0n:
      Arith.absurd({False{} == True{} : Bool}, Arith.bool_false_ne_true(hle))
    case 1n+ap 1n+bp:
      nat_lt_of_le_neq(ap, bp, hle, hne)

law nat_sub_le_self:
  for +a: Nat
  for +b: Nat
  {Nat.is_le(Nat.sub(a, b), a) == True{} : Bool}

def nat_sub_le_self(a, b):
  match a b:
    case 0n _:
      {==}
    case 1n+ap 0n:
      Arith.nat_le_refl(ap)
    case 1n+ap 1n+bp:
      Arith.nat_le_trans(Nat.sub(ap, bp), ap, 1n+ap,
        nat_sub_le_self(ap, bp),
        Arith.nat_lt_implies_le(ap, 1n+ap, Arith.nat_lt_succ_self(ap)))

law nat_le_zero_to_eq:
  for +a: Nat
  for h: {Nat.is_le(a, 0n) == True{} : Bool}
  {a == 0n : Nat}

def nat_le_zero_to_eq(a, h):
  match a:
    case 0n:
      {==}
    case 1n+ap:
      Arith.absurd({1n+ap == 0n : Nat}, Arith.bool_false_ne_true(h))

law nat_le_mul_two:
  for +q: Nat
  {Nat.is_le(q, Nat.mul(q, 2n)) == True{} : Bool}

def nat_le_mul_two(q):
  match q:
    case 0n:
      {==}
    case 1n+qp:
      Arith.nat_le_trans(qp, Nat.mul(qp, 2n), 1n+Nat.mul(qp, 2n),
        nat_le_mul_two(qp),
        Arith.nat_lt_implies_le(Nat.mul(qp, 2n), 1n+Nat.mul(qp, 2n), Arith.nat_lt_succ_self(Nat.mul(qp, 2n))))

law half_le_pred_go:
  for +q: Nat
  for +r: Nat
  for +dp: Nat
  for e: {Nat.add(Nat.mul(q, 2n), r) == 1n+dp : Nat}
  {Nat.is_le(q, dp) == True{} : Bool}

def half_le_pred_go(q, r, dp, e):
  match q:
    case 0n:
      Arith.nat_le_zero(dp)
    case 1n+qp:
      e_dp = Arith.nat_succ_inj(1n+Nat.add(Nat.mul(qp, 2n), r), dp, e)
      h1 = Arith.nat_le_trans(qp, Nat.mul(qp, 2n), Nat.add(Nat.mul(qp, 2n), r),
        nat_le_mul_two(qp),
        Arith.nat_le_add_r(Nat.mul(qp, 2n), r))
      Equal.trans(Bool, Nat.is_le(1n+qp, dp), Nat.is_le(1n+qp, 1n+Nat.add(Nat.mul(qp, 2n), r)), True{},
        cong(Nat, Bool, dp, 1n+Nat.add(Nat.mul(qp, 2n), r), x => Nat.is_le(1n+qp, x),
          Equal.sym(Nat, 1n+Nat.add(Nat.mul(qp, 2n), r), dp, e_dp)),
        h1)

law half_le_pred:
  for +dp: Nat
  {Nat.is_le(Nat.div(1n+dp, 2n), dp) == True{} : Bool}

def half_le_pred(dp):
  half_le_pred_go(Nat.div(1n+dp, 2n), Nat.mod(1n+dp, 2n), dp, Arith.divmod_euclid(1n+dp, 1n))

law add_sub_assoc_r:
  for +a: Nat
  for +b: Nat
  for +c: Nat
  for hle: {Nat.is_le(c, b) == True{} : Bool}
  {Nat.sub(Nat.add(a, b), Nat.add(a, c)) == Nat.sub(b, c) : Nat}

def add_sub_assoc_r(a, b, c, hle):
  match a:
    case 0n:
      {==}
    case 1n+ap:
      add_sub_assoc_r(ap, b, c, hle)

law add_comm_mid:
  for +a: Nat
  for +b: Nat
  for +c: Nat
  {Nat.add(a, Nat.add(b, c)) == Nat.add(b, Nat.add(a, c)) : Nat}

def add_comm_mid(a, b, c):
  e1 = Equal.sym(Nat, Nat.add(Nat.add(a, b), c), Nat.add(a, Nat.add(b, c)), Arith.add_assoc(a, b, c))
  e2 = cong(Nat, Nat, Nat.add(a, b), Nat.add(b, a), x => Nat.add(x, c), Arith.add_comm(a, b))
  e3 = Arith.add_assoc(b, a, c)
  Equal.trans(Nat, Nat.add(a, Nat.add(b, c)), Nat.add(Nat.add(b, a), c), Nat.add(b, Nat.add(a, c)),
    Equal.trans(Nat, Nat.add(a, Nat.add(b, c)), Nat.add(Nat.add(a, b), c), Nat.add(Nat.add(b, a), c), e1, e2),
    e3)

def maybe_send_disc(ms: Maybe<&2, M.SendRec>) -> Type:
  match ms:
    case None{}:
      Empty
    case Some{_}:
      Unit

law none_ne_some_send:
  for -s: M.SendRec
  for e: {None{} == Some{s} : Maybe<&2, M.SendRec>}
  Empty

def none_ne_some_send(s, e):
  %Equal.sym(Maybe<&2, M.SendRec>, None{}, Some{s}, e) : maybe_send_disc(_)
  Unit{}

def send_id_proj(ms: Maybe<&2, M.SendRec>) -> Nat:
  match ms:
    case None{}:
      0n
    case Some{M.SRec{id, _, _, _, _, _}}:
      id

def send_amt_proj(ms: Maybe<&2, M.SendRec>) -> Nat:
  match ms:
    case None{}:
      0n
    case Some{M.SRec{_, _, _, amt, _, _}}:
      amt

def send_rcvd_proj(ms: Maybe<&2, M.SendRec>) -> Bool:
  match ms:
    case None{}:
      False{}
    case Some{M.SRec{_, _, _, _, _, rcvd}}:
      rcvd

def send_inner(ms: Maybe<&2, M.SendRec>, fallback: M.SendRec) -> M.SendRec:
  match ms:
    case None{}:
      fallback
    case Some{s}:
      s

law some_send_inj:
  for -s1: M.SendRec
  for +s2: M.SendRec
  for e: {Some{s1} == Some{s2} : Maybe<&2, M.SendRec>}
  {s1 == s2 : M.SendRec}

def some_send_inj(s1, s2, e):
  Equal.cong(Maybe<&2, M.SendRec>, M.SendRec, m => send_inner(m, s2), Some{s1}, Some{s2}, e)

def ledger_status_ok_disc(st: M.LedgerStatus) -> Type:
  match st:
    case M.LOk{}:
      Unit
    case _:
      Empty

law lerr_ne_lok:
  for st: M.LedgerStatus
  for e: {st == M.LOk{} : M.LedgerStatus}
  ledger_status_ok_disc(st)

def lerr_ne_lok(st, e):
  %Equal.sym(M.LedgerStatus, st, M.LOk{}, e) : ledger_status_ok_disc(_)
  Unit{}

def verify_res_disc(r: M.VerifyRes) -> Type:
  match r:
    case M.VAccept{_}:
      Unit
    case M.VReject{}:
      Empty

law vreject_ne_vaccept:
  for -l: M.Ledger
  for e: {M.VReject{} == M.VAccept{l} : M.VerifyRes}
  Empty

def vreject_ne_vaccept(l, e):
  %Equal.sym(M.VerifyRes, M.VReject{}, M.VAccept{l}, e) : verify_res_disc(_)
  Unit{}

def verify_res_inner(r: M.VerifyRes, fb: M.Ledger) -> M.Ledger:
  match r:
    case M.VAccept{l}:
      l
    case M.VReject{}:
      fb

law vaccept_inj:
  for -l1: M.Ledger
  for +l2: M.Ledger
  for e: {M.VAccept{l1} == M.VAccept{l2} : M.VerifyRes}
  {l1 == l2 : M.Ledger}

def vaccept_inj(l1, l2, e):
  Equal.cong(M.VerifyRes, M.Ledger, r => verify_res_inner(r, l2), M.VAccept{l1}, M.VAccept{l2}, e)

def tb_status_ok_disc(st: M.TokenBurnStatus) -> Type:
  match st:
    case M.TBOk{}:
      Unit
    case M.TBErrUnderflow{}:
      Empty

law tberr_ne_tbok:
  for e: {M.TBErrUnderflow{} == M.TBOk{} : M.TokenBurnStatus}
  Empty

def tberr_ne_tbok(e):
  %Equal.sym(M.TokenBurnStatus, M.TBErrUnderflow{}, M.TBOk{}, e) : tb_status_ok_disc(_)
  Unit{}

law nat_le_add_succ_false:
  for s: Nat
  for k: Nat
  {Nat.is_le(1n+Nat.add(s, k), s) == False{} : Bool}

def nat_le_add_succ_false(s, k):
  match s:
    case 0n:
      {==}
    case 1n+sp:
      nat_le_add_succ_false(sp, k)

# =============================================================================
# Section 1: Dual-Ledger Conservation & Account/Send Lemmas (Laws 1-12, 20)
# =============================================================================

# --- Account sum lemmas ---

law accts_debit_sum_step:
  for hit: Bool
  for +ea: Nat
  for +eb: Nat
  for +eh: Nat
  for +amt: Nat
  for +bump_h: Bool
  for +rest: List<&2, M.Acct>
  for +a: Nat
  for hle: {Nat.is_le(amt, M.pick_nat(hit, eb, M.accts_get_bal(rest, a))) == True{} : Bool}
  for ih: ({Nat.is_le(amt, M.accts_get_bal(rest, a)) == True{} : Bool} ->
           {Nat.add(amt, M.sum_balances(M.accts_debit_go(rest, a, amt, bump_h))) == M.sum_balances(rest) : Nat})
  {Nat.add(amt, M.sum_balances(M.accts_debit_step(hit, ea, eb, eh, amt, bump_h, rest, M.accts_debit_go(rest, a, amt, bump_h)))) ==
   Nat.add(eb, M.sum_balances(rest)) : Nat}

def accts_debit_sum_step(hit, ea, eb, eh, amt, bump_h, rest, a, hle, ih):
  match hit bump_h:
    case True{} True{}:
      Equal.trans(Nat,
        Nat.add(amt, Nat.add(Nat.sub(eb, amt), M.sum_balances(rest))),
        Nat.add(Nat.add(amt, Nat.sub(eb, amt)), M.sum_balances(rest)),
        Nat.add(eb, M.sum_balances(rest)),
        Equal.sym(Nat, Nat.add(Nat.add(amt, Nat.sub(eb, amt)), M.sum_balances(rest)),
          Nat.add(amt, Nat.add(Nat.sub(eb, amt), M.sum_balances(rest))),
          Arith.add_assoc(amt, Nat.sub(eb, amt), M.sum_balances(rest))),
        cong(Nat, Nat, Nat.add(amt, Nat.sub(eb, amt)), eb, x => Nat.add(x, M.sum_balances(rest)),
          Arith.nat_le_add_sub(eb, amt, hle)))
    case True{} False{}:
      Equal.trans(Nat,
        Nat.add(amt, Nat.add(Nat.sub(eb, amt), M.sum_balances(rest))),
        Nat.add(Nat.add(amt, Nat.sub(eb, amt)), M.sum_balances(rest)),
        Nat.add(eb, M.sum_balances(rest)),
        Equal.sym(Nat, Nat.add(Nat.add(amt, Nat.sub(eb, amt)), M.sum_balances(rest)),
          Nat.add(amt, Nat.add(Nat.sub(eb, amt), M.sum_balances(rest))),
          Arith.add_assoc(amt, Nat.sub(eb, amt), M.sum_balances(rest))),
        cong(Nat, Nat, Nat.add(amt, Nat.sub(eb, amt)), eb, x => Nat.add(x, M.sum_balances(rest)),
          Arith.nat_le_add_sub(eb, amt, hle)))
    case False{} _:
      Equal.trans(Nat,
        Nat.add(amt, Nat.add(eb, M.sum_balances(M.accts_debit_go(rest, a, amt, bump_h)))),
        Nat.add(eb, Nat.add(amt, M.sum_balances(M.accts_debit_go(rest, a, amt, bump_h)))),
        Nat.add(eb, M.sum_balances(rest)),
        add_comm_mid(amt, eb, M.sum_balances(M.accts_debit_go(rest, a, amt, bump_h))),
        cong(Nat, Nat, Nat.add(amt, M.sum_balances(M.accts_debit_go(rest, a, amt, bump_h))), M.sum_balances(rest),
          x => Nat.add(eb, x), ih(hle)))

law accts_debit_sum:
  for xs: List<&2, M.Acct>
  for +a: Nat
  for +amt: Nat
  for +bump_h: Bool
  for hle: {Nat.is_le(amt, M.accts_get_bal(xs, a)) == True{} : Bool}
  {Nat.add(amt, M.sum_balances(M.accts_debit_go(xs, a, amt, bump_h))) == M.sum_balances(xs) : Nat}

def accts_debit_sum(xs, a, amt, bump_h, hle):
  match xs:
    case Nil{}:
      match bump_h:
        case True{}:
          Equal.trans(Nat, Nat.add(amt, 0n), amt, 0n, Arith.add_zero_r(amt), nat_le_zero_to_eq(amt, hle))
        case False{}:
          Equal.trans(Nat, Nat.add(amt, 0n), amt, 0n, Arith.add_zero_r(amt), nat_le_zero_to_eq(amt, hle))
    case M.AcctRec{+ea, +eb, +eh} <> +rest:
      accts_debit_sum_step(Nat.is_eq(ea, a), ea, eb, eh, amt, bump_h, rest, a, hle,
        h => accts_debit_sum(rest, a, amt, bump_h, h))

law accts_credit_sum_step:
  for hit: Bool
  for +ea: Nat
  for +eb: Nat
  for +eh: Nat
  for +amt: Nat
  for +bump_h: Bool
  for +rest: List<&2, M.Acct>
  for +a: Nat
  for ih: {M.sum_balances(M.accts_credit_go(rest, a, amt, bump_h)) == Nat.add(amt, M.sum_balances(rest)) : Nat}
  {M.sum_balances(M.accts_credit_step(hit, ea, eb, eh, amt, bump_h, rest, M.accts_credit_go(rest, a, amt, bump_h))) ==
   Nat.add(amt, Nat.add(eb, M.sum_balances(rest))) : Nat}

def accts_credit_sum_step(hit, ea, eb, eh, amt, bump_h, rest, a, ih):
  match hit bump_h:
    case True{} True{}:
      Equal.trans(Nat,
        Nat.add(Nat.add(eb, amt), M.sum_balances(rest)),
        Nat.add(Nat.add(amt, eb), M.sum_balances(rest)),
        Nat.add(amt, Nat.add(eb, M.sum_balances(rest))),
        cong(Nat, Nat, Nat.add(eb, amt), Nat.add(amt, eb), x => Nat.add(x, M.sum_balances(rest)), Arith.add_comm(eb, amt)),
        Arith.add_assoc(amt, eb, M.sum_balances(rest)))
    case True{} False{}:
      Equal.trans(Nat,
        Nat.add(Nat.add(eb, amt), M.sum_balances(rest)),
        Nat.add(Nat.add(amt, eb), M.sum_balances(rest)),
        Nat.add(amt, Nat.add(eb, M.sum_balances(rest))),
        cong(Nat, Nat, Nat.add(eb, amt), Nat.add(amt, eb), x => Nat.add(x, M.sum_balances(rest)), Arith.add_comm(eb, amt)),
        Arith.add_assoc(amt, eb, M.sum_balances(rest)))
    case False{} _:
      Equal.trans(Nat,
        Nat.add(eb, M.sum_balances(M.accts_credit_go(rest, a, amt, bump_h))),
        Nat.add(eb, Nat.add(amt, M.sum_balances(rest))),
        Nat.add(amt, Nat.add(eb, M.sum_balances(rest))),
        cong(Nat, Nat, M.sum_balances(M.accts_credit_go(rest, a, amt, bump_h)), Nat.add(amt, M.sum_balances(rest)),
          x => Nat.add(eb, x), ih),
        add_comm_mid(eb, amt, M.sum_balances(rest)))

law accts_credit_sum:
  for xs: List<&2, M.Acct>
  for +a: Nat
  for +amt: Nat
  for +bump_h: Bool
  {M.sum_balances(M.accts_credit_go(xs, a, amt, bump_h)) == Nat.add(amt, M.sum_balances(xs)) : Nat}

def accts_credit_sum(xs, a, amt, bump_h):
  match xs:
    case Nil{}:
      match bump_h:
        case True{}:
          {==}
        case False{}:
          {==}
    case M.AcctRec{+ea, +eb, +eh} <> +rest:
      accts_credit_sum_step(Nat.is_eq(ea, a), ea, eb, eh, amt, bump_h, rest, a,
        accts_credit_sum(rest, a, amt, bump_h))

law accts_credit_get_bal_same_step:
  for hit: Bool
  for +ea: Nat
  for +eb: Nat
  for +eh: Nat
  for +amt: Nat
  for +rest: List<&2, M.Acct>
  for +a: Nat
  for hhit: {Nat.is_eq(ea, a) == hit : Bool}
  for ih: {M.accts_get_bal(M.accts_credit_go(rest, a, amt, True{}), a) == Nat.add(M.accts_get_bal(rest, a), amt) : Nat}
  {M.accts_get_bal(M.accts_credit_step(hit, ea, eb, eh, amt, True{}, rest, M.accts_credit_go(rest, a, amt, True{})), a) ==
   Nat.add(M.pick_nat(hit, eb, M.accts_get_bal(rest, a)), amt) : Nat}

def accts_credit_get_bal_same_step(hit, ea, eb, eh, amt, rest, a, hhit, ih):
  match hit:
    case True{}:
      %sym_t(Nat.is_eq(ea, a), hhit) :
        {M.pick_nat(_, Nat.add(eb, amt), M.accts_get_bal(rest, a)) == Nat.add(eb, amt) : Nat}
      {==}
    case False{}:
      %sym_f(Nat.is_eq(ea, a), hhit) :
        {M.pick_nat(_, eb, M.accts_get_bal(M.accts_credit_go(rest, a, amt, True{}), a)) ==
         Nat.add(M.accts_get_bal(rest, a), amt) : Nat}
      ih

law accts_credit_get_bal_same:
  for xs: List<&2, M.Acct>
  for +a: Nat
  for +amt: Nat
  {M.accts_get_bal(M.accts_credit_go(xs, a, amt, True{}), a) == Nat.add(M.accts_get_bal(xs, a), amt) : Nat}

def accts_credit_get_bal_same(xs, a, amt):
  match xs:
    case Nil{}:
      %sym_t(Nat.is_eq(a, a), Arith.nat_eq_refl(a)) :
        {M.pick_nat(_, amt, 0n) == amt : Nat}
      {==}
    case M.AcctRec{+ea, +eb, +eh} <> +rest:
      accts_credit_get_bal_same_step(Nat.is_eq(ea, a), ea, eb, eh, amt, rest, a, {==}, accts_credit_get_bal_same(rest, a, amt))

law accts_credit_get_height_same_step:
  for hit: Bool
  for +ea: Nat
  for +eb: Nat
  for +eh: Nat
  for +amt: Nat
  for +rest: List<&2, M.Acct>
  for +a: Nat
  for hhit: {Nat.is_eq(ea, a) == hit : Bool}
  for ih: {M.accts_get_height(M.accts_credit_go(rest, a, amt, True{}), a) == 1n+M.accts_get_height(rest, a) : Nat}
  {M.accts_get_height(M.accts_credit_step(hit, ea, eb, eh, amt, True{}, rest, M.accts_credit_go(rest, a, amt, True{})), a) ==
   1n+M.pick_nat(hit, eh, M.accts_get_height(rest, a)) : Nat}

def accts_credit_get_height_same_step(hit, ea, eb, eh, amt, rest, a, hhit, ih):
  match hit:
    case True{}:
      %sym_t(Nat.is_eq(ea, a), hhit) :
        {M.pick_nat(_, 1n+eh, M.accts_get_height(rest, a)) == 1n+eh : Nat}
      {==}
    case False{}:
      %sym_f(Nat.is_eq(ea, a), hhit) :
        {M.pick_nat(_, eh, M.accts_get_height(M.accts_credit_go(rest, a, amt, True{}), a)) ==
         1n+M.accts_get_height(rest, a) : Nat}
      ih

law accts_credit_get_height_same:
  for xs: List<&2, M.Acct>
  for +a: Nat
  for +amt: Nat
  {M.accts_get_height(M.accts_credit_go(xs, a, amt, True{}), a) == 1n+M.accts_get_height(xs, a) : Nat}

def accts_credit_get_height_same(xs, a, amt):
  match xs:
    case Nil{}:
      %sym_t(Nat.is_eq(a, a), Arith.nat_eq_refl(a)) :
        {M.pick_nat(_, 1n, 0n) == 1n : Nat}
      {==}
    case M.AcctRec{+ea, +eb, +eh} <> +rest:
      accts_credit_get_height_same_step(Nat.is_eq(ea, a), ea, eb, eh, amt, rest, a, {==}, accts_credit_get_height_same(rest, a, amt))

# --- Send list conservation & lookup lemmas ---

law sends_confirm_one_sum_step:
  for hit: Bool
  for eid: Nat
  for fr: Nat
  for to: Nat
  for +amt: Nat
  for conf: Bool
  for +rcvd: Bool
  for rest: List<&2, M.SendRec>
  for +sid: Nat
  for ih: {M.sum_unreceived(M.sends_confirm_one(rest, sid)) == M.sum_unreceived(rest) : Nat}
  {M.sum_unreceived(M.sends_confirm_step(hit, eid, fr, to, amt, conf, rcvd, rest, M.sends_confirm_one(rest, sid))) ==
   Nat.add(M.send_unreceived_val(rcvd, amt), M.sum_unreceived(rest)) : Nat}

def sends_confirm_one_sum_step(hit, eid, fr, to, amt, conf, rcvd, rest, sid, ih):
  match hit:
    case True{}:
      {==}
    case False{}:
      cong(Nat, Nat, M.sum_unreceived(M.sends_confirm_one(rest, sid)), M.sum_unreceived(rest),
        x => Nat.add(M.send_unreceived_val(rcvd, amt), x), ih)

law sends_confirm_one_sum:
  for xs: List<&2, M.SendRec>
  for +sid: Nat
  {M.sum_unreceived(M.sends_confirm_one(xs, sid)) == M.sum_unreceived(xs) : Nat}

def sends_confirm_one_sum(xs, sid):
  match xs:
    case Nil{}:
      {==}
    case M.SRec{+eid, +fr, +to, +amt, +conf, +rcvd} <> +rest:
      sends_confirm_one_sum_step(Nat.is_eq(eid, sid), eid, fr, to, amt, conf, rcvd, rest, sid,
        sends_confirm_one_sum(rest, sid))

law sends_confirm_many_sum:
  for ids: List<&2, Nat>
  for +sends: List<&2, M.SendRec>
  {M.sum_unreceived(M.sends_confirm_many(ids, sends)) == M.sum_unreceived(sends) : Nat}

def sends_confirm_many_sum(ids, sends):
  match ids:
    case Nil{}:
      {==}
    case +sid <> rest:
      Equal.trans(Nat,
        M.sum_unreceived(M.sends_confirm_many(rest, M.sends_confirm_one(sends, sid))),
        M.sum_unreceived(M.sends_confirm_one(sends, sid)),
        M.sum_unreceived(sends),
        sends_confirm_many_sum(rest, M.sends_confirm_one(sends, sid)),
        sends_confirm_one_sum(sends, sid))

law sends_mark_received_sum_step:
  for hit: Bool
  for +eid: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +conf: Bool
  for +rcvd: Bool
  for +rest: List<&2, M.SendRec>
  for +sid: Nat
  for +f_fr: Nat
  for +f_to: Nat
  for +f_amt: Nat
  for +f_conf: Bool
  for hfind: {M.pick_maybe_send(hit, M.SRec{eid, fr, to, amt, conf, rcvd}, M.sends_find(rest, sid)) ==
              Some{M.SRec{sid, f_fr, f_to, f_amt, f_conf, False{}}} : Maybe<&2, M.SendRec>}
  for ih: ({M.sends_find(rest, sid) == Some{M.SRec{sid, f_fr, f_to, f_amt, f_conf, False{}}} : Maybe<&2, M.SendRec>} ->
           {Nat.add(f_amt, M.sum_unreceived(M.sends_mark_received(rest, sid))) == M.sum_unreceived(rest) : Nat})
  {Nat.add(f_amt, M.sum_unreceived(M.sends_mark_received_step(hit, eid, fr, to, amt, conf, rcvd, rest, M.sends_mark_received(rest, sid)))) ==
   Nat.add(M.send_unreceived_val(rcvd, amt), M.sum_unreceived(rest)) : Nat}

def sends_mark_received_sum_step(hit, eid, fr, to, amt, conf, rcvd, rest, sid, f_fr, f_to, f_amt, f_conf, hfind, ih):
  match hit:
    case True{}:
      dup_k(Maybe<&2, M.SendRec>,
        Some{M.SRec{eid, fr, to, amt, conf, rcvd}},
        Some{M.SRec{sid, f_fr, f_to, f_amt, f_conf, False{}}},
        {Nat.add(f_amt, M.sum_unreceived(rest)) == Nat.add(M.send_unreceived_val(rcvd, amt), M.sum_unreceived(rest)) : Nat},
        hfind)(hf1 => hf2 =>
          e_amt = cong(Maybe<&2, M.SendRec>, Nat,
            Some{M.SRec{eid, fr, to, amt, conf, rcvd}},
            Some{M.SRec{sid, f_fr, f_to, f_amt, f_conf, False{}}},
            send_amt_proj, hf1)
          e_rcvd = cong(Maybe<&2, M.SendRec>, Bool,
            Some{M.SRec{eid, fr, to, amt, conf, rcvd}},
            Some{M.SRec{sid, f_fr, f_to, f_amt, f_conf, False{}}},
            send_rcvd_proj, hf2)
          %sym_f(rcvd, e_rcvd) :
            {Nat.add(f_amt, M.sum_unreceived(rest)) == Nat.add(M.send_unreceived_val(_, amt), M.sum_unreceived(rest)) : Nat}
          cong(Nat, Nat, f_amt, amt, x => Nat.add(x, M.sum_unreceived(rest)), Equal.sym(Nat, amt, f_amt, e_amt)))
    case False{}:
      Equal.trans(Nat,
        Nat.add(f_amt, Nat.add(M.send_unreceived_val(rcvd, amt), M.sum_unreceived(M.sends_mark_received(rest, sid)))),
        Nat.add(M.send_unreceived_val(rcvd, amt), Nat.add(f_amt, M.sum_unreceived(M.sends_mark_received(rest, sid)))),
        Nat.add(M.send_unreceived_val(rcvd, amt), M.sum_unreceived(rest)),
        add_comm_mid(f_amt, M.send_unreceived_val(rcvd, amt), M.sum_unreceived(M.sends_mark_received(rest, sid))),
        cong(Nat, Nat, Nat.add(f_amt, M.sum_unreceived(M.sends_mark_received(rest, sid))), M.sum_unreceived(rest),
          x => Nat.add(M.send_unreceived_val(rcvd, amt), x), ih(hfind)))

law sends_mark_received_sum:
  for xs: List<&2, M.SendRec>
  for +sid: Nat
  for +f_fr: Nat
  for +f_to: Nat
  for +f_amt: Nat
  for +f_conf: Bool
  for hfind: {M.sends_find(xs, sid) == Some{M.SRec{sid, f_fr, f_to, f_amt, f_conf, False{}}} : Maybe<&2, M.SendRec>}
  {Nat.add(f_amt, M.sum_unreceived(M.sends_mark_received(xs, sid))) == M.sum_unreceived(xs) : Nat}

def sends_mark_received_sum(xs, sid, f_fr, f_to, f_amt, f_conf, hfind):
  match xs:
    case Nil{}:
      Arith.absurd({Nat.add(f_amt, 0n) == 0n : Nat},
        none_ne_some_send(M.SRec{sid, f_fr, f_to, f_amt, f_conf, False{}}, hfind))
    case M.SRec{+eid, +fr, +to, +amt, +conf, +rcvd} <> +rest:
      sends_mark_received_sum_step(Nat.is_eq(eid, sid), eid, fr, to, amt, conf, rcvd, rest, sid, f_fr, f_to, f_amt, f_conf, hfind,
        h => sends_mark_received_sum(rest, sid, f_fr, f_to, f_amt, f_conf, h))

# --- Law 1: no_value_created ---

law send_preserves_total_bal:
  for bal_ok: Bool
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +from: Nat
  for +to: Nat
  for +amt: Nat
  for hbal: {M.send_balance_ok(M.accts_get_bal(accts, from), amt) == bal_ok : Bool}
  {M.ledger_total_value(M.lsr_ledger(M.ledger_send_bal(bal_ok, accts, sends, nid, from, to, amt))) ==
   Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def send_preserves_total_bal(bal_ok, accts, sends, nid, from, to, amt, hbal):
  match bal_ok:
    case False{}:
      {==}
    case True{}:
      +sb1 = M.sum_balances(M.accts_debit_go(accts, from, amt, True{}))
      +su = M.sum_unreceived(sends)
      e1 = Equal.sym(Nat, Nat.add(Nat.add(sb1, amt), su), Nat.add(sb1, Nat.add(amt, su)), Arith.add_assoc(sb1, amt, su))
      e2 = cong(Nat, Nat, Nat.add(sb1, amt), Nat.add(amt, sb1), x => Nat.add(x, su), Arith.add_comm(sb1, amt))
      e3 = cong(Nat, Nat, Nat.add(amt, sb1), M.sum_balances(accts), x => Nat.add(x, su),
             accts_debit_sum(accts, from, amt, True{}, hbal))
      Equal.trans(Nat, Nat.add(sb1, Nat.add(amt, su)), Nat.add(Nat.add(amt, sb1), su), Nat.add(M.sum_balances(accts), su),
        Equal.trans(Nat, Nat.add(sb1, Nat.add(amt, su)), Nat.add(Nat.add(sb1, amt), su), Nat.add(Nat.add(amt, sb1), su), e1, e2),
        e3)

law send_preserves_total_ht:
  for ht_ok: Bool
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +from: Nat
  for +to: Nat
  for +amt: Nat
  {M.ledger_total_value(M.lsr_ledger(M.ledger_send_ht(ht_ok, accts, sends, nid, from, to, amt))) ==
   Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def send_preserves_total_ht(ht_ok, accts, sends, nid, from, to, amt):
  match ht_ok:
    case False{}:
      {==}
    case True{}:
      send_preserves_total_bal(M.send_balance_ok(M.accts_get_bal(accts, from), amt), accts, sends, nid, from, to, amt, {==})

law send_preserves_total:
  for l: M.Ledger
  for +from: Nat
  for +to: Nat
  for +amt: Nat
  for +h: Nat
  {M.ledger_total_value(M.lsr_ledger(M.ledger_send(l, from, to, amt, h))) == M.ledger_total_value(l) : Nat}

def send_preserves_total(l, from, to, amt, h):
  match l:
    case M.Led{+accts, sends, nid}:
      send_preserves_total_ht(M.send_height_ok(h, M.accts_get_height(accts, from)), accts, sends, nid, from, to, amt)

law confirm_preserves_total:
  for l: M.Ledger
  for ids: List<&2, Nat>
  {M.ledger_total_value(M.confirm_momentum(l, ids)) == M.ledger_total_value(l) : Nat}

def confirm_preserves_total(l, ids):
  match l:
    case M.Led{accts, sends, _}:
      cong(Nat, Nat, M.sum_unreceived(M.sends_confirm_many(ids, sends)), M.sum_unreceived(sends),
        x => Nat.add(M.sum_balances(accts), x), sends_confirm_many_sum(ids, sends))

law sends_find_id_eq_step:
  for hit: Bool
  for +eid: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +conf: Bool
  for +rcvd: Bool
  for rest: List<&2, M.SendRec>
  for +sid: Nat
  for +fid: Nat
  for +f_fr: Nat
  for +f_to: Nat
  for +f_amt: Nat
  for +f_conf: Bool
  for +f_rcvd: Bool
  for hhit: {Nat.is_eq(eid, sid) == hit : Bool}
  for hfind: {M.pick_maybe_send(hit, M.SRec{eid, fr, to, amt, conf, rcvd}, M.sends_find(rest, sid)) ==
              Some{M.SRec{fid, f_fr, f_to, f_amt, f_conf, f_rcvd}} : Maybe<&2, M.SendRec>}
  for ih: ({M.sends_find(rest, sid) == Some{M.SRec{fid, f_fr, f_to, f_amt, f_conf, f_rcvd}} : Maybe<&2, M.SendRec>} -> {fid == sid : Nat})
  {fid == sid : Nat}

def sends_find_id_eq_step(hit, eid, fr, to, amt, conf, rcvd, rest, sid, fid, f_fr, f_to, f_amt, f_conf, f_rcvd, hhit, hfind, ih):
  match hit:
    case True{}:
      e_eid_fid = cong(Maybe<&2, M.SendRec>, Nat,
        Some{M.SRec{eid, fr, to, amt, conf, rcvd}},
        Some{M.SRec{fid, f_fr, f_to, f_amt, f_conf, f_rcvd}},
        send_id_proj, hfind)
      Equal.trans(Nat, fid, eid, sid, Equal.sym(Nat, eid, fid, e_eid_fid), Arith.nat_eq_to_equal(eid, sid, hhit))
    case False{}:
      ih(hfind)

law sends_find_id_eq:
  for xs: List<&2, M.SendRec>
  for +sid: Nat
  for +fid: Nat
  for +f_fr: Nat
  for +f_to: Nat
  for +f_amt: Nat
  for +f_conf: Bool
  for +f_rcvd: Bool
  for hfind: {M.sends_find(xs, sid) == Some{M.SRec{fid, f_fr, f_to, f_amt, f_conf, f_rcvd}} : Maybe<&2, M.SendRec>}
  {fid == sid : Nat}

def sends_find_id_eq(xs, sid, fid, f_fr, f_to, f_amt, f_conf, f_rcvd, hfind):
  match xs:
    case Nil{}:
      Arith.absurd({fid == sid : Nat}, none_ne_some_send(M.SRec{fid, f_fr, f_to, f_amt, f_conf, f_rcvd}, hfind))
    case M.SRec{+eid, +fr, +to, +amt, +conf, +rcvd} <> +rest:
      sends_find_id_eq_step(Nat.is_eq(eid, sid), eid, fr, to, amt, conf, rcvd, rest, sid, fid, f_fr, f_to, f_amt, f_conf, f_rcvd, {==}, hfind,
        h => sends_find_id_eq(rest, sid, fid, f_fr, f_to, f_amt, f_conf, f_rcvd, h))

law recv_preserves_total_already:
  for already: Bool
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +recv: Nat
  for +sid: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +conf: Bool
  for hfind: {M.sends_find(sends, sid) == Some{M.SRec{sid, fr, to, amt, conf, already}} : Maybe<&2, M.SendRec>}
  {M.ledger_total_value(M.lsr_ledger(M.ledger_recv_already(already, accts, sends, nid, recv, sid, amt))) ==
   Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def recv_preserves_total_already(already, accts, sends, nid, recv, sid, fr, to, amt, conf, hfind):
  match already:
    case True{}:
      {==}
    case False{}:
      +sb = M.sum_balances(accts)
      +su1 = M.sum_unreceived(M.sends_mark_received(sends, sid))
      e1 = cong(Nat, Nat, M.sum_balances(M.accts_credit_go(accts, recv, amt, True{})), Nat.add(amt, sb),
             x => Nat.add(x, su1), accts_credit_sum(accts, recv, amt, True{}))
      e2 = cong(Nat, Nat, Nat.add(amt, sb), Nat.add(sb, amt), x => Nat.add(x, su1), Arith.add_comm(amt, sb))
      e3 = Arith.add_assoc(sb, amt, su1)
      e4 = cong(Nat, Nat, Nat.add(amt, su1), M.sum_unreceived(sends), x => Nat.add(sb, x),
             sends_mark_received_sum(sends, sid, fr, to, amt, conf, hfind))
      Equal.trans(Nat,
        Nat.add(M.sum_balances(M.accts_credit_go(accts, recv, amt, True{})), su1),
        Nat.add(sb, Nat.add(amt, su1)),
        Nat.add(sb, M.sum_unreceived(sends)),
        Equal.trans(Nat,
          Nat.add(M.sum_balances(M.accts_credit_go(accts, recv, amt, True{})), su1),
          Nat.add(Nat.add(sb, amt), su1),
          Nat.add(sb, Nat.add(amt, su1)),
          Equal.trans(Nat,
            Nat.add(M.sum_balances(M.accts_credit_go(accts, recv, amt, True{})), su1),
            Nat.add(Nat.add(amt, sb), su1),
            Nat.add(Nat.add(sb, amt), su1),
            e1, e2),
          e3),
        e4)

law recv_preserves_total_addr:
  for addr_ok: Bool
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +recv: Nat
  for +sid: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +conf: Bool
  for +rcvd: Bool
  for hfind: {M.sends_find(sends, sid) == Some{M.SRec{sid, fr, to, amt, conf, rcvd}} : Maybe<&2, M.SendRec>}
  {M.ledger_total_value(M.lsr_ledger(M.ledger_recv_addr(addr_ok, accts, sends, nid, recv, sid, amt, rcvd))) ==
   Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def recv_preserves_total_addr(addr_ok, accts, sends, nid, recv, sid, fr, to, amt, conf, rcvd, hfind):
  match addr_ok:
    case False{}:
      {==}
    case True{}:
      recv_preserves_total_already(rcvd, accts, sends, nid, recv, sid, fr, to, amt, conf, hfind)

law recv_preserves_total_conf:
  for conf_ok: Bool
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +recv: Nat
  for +sid: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +conf: Bool
  for +rcvd: Bool
  for +strict: Bool
  for hfind: {M.sends_find(sends, sid) == Some{M.SRec{sid, fr, to, amt, conf, rcvd}} : Maybe<&2, M.SendRec>}
  {M.ledger_total_value(M.lsr_ledger(M.ledger_recv_conf(conf_ok, accts, sends, nid, recv, sid, to, amt, rcvd, strict))) ==
   Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def recv_preserves_total_conf(conf_ok, accts, sends, nid, recv, sid, fr, to, amt, conf, rcvd, strict, hfind):
  match conf_ok:
    case False{}:
      {==}
    case True{}:
      recv_preserves_total_addr(M.recv_addressee_ok(strict, recv, to), accts, sends, nid, recv, sid, fr, to, amt, conf, rcvd, hfind)

law recv_preserves_total_found:
  for ms: Maybe<&2, M.SendRec>
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +recv: Nat
  for +sid: Nat
  for +strict: Bool
  for hms: {M.sends_find(sends, sid) == ms : Maybe<&2, M.SendRec>}
  {M.ledger_total_value(M.lsr_ledger(M.ledger_recv_found(ms, accts, sends, nid, recv, sid, strict))) ==
   Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def recv_preserves_total_found(ms, accts, sends, nid, recv, sid, strict, hms):
  match ms:
    case None{}:
      {==}
    case Some{M.SRec{+fid, +fr, +to, +amt, +conf, +rcvd}}:
      dup_k(Maybe<&2, M.SendRec>, M.sends_find(sends, sid), Some{M.SRec{fid, fr, to, amt, conf, rcvd}},
        {M.ledger_total_value(M.lsr_ledger(M.ledger_recv_conf(M.recv_check_confirmed(conf), accts, sends, nid, recv, sid, to, amt, rcvd, strict))) ==
         Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}, hms)(hm1 => hm2 =>
          e_id = sends_find_id_eq(sends, sid, fid, fr, to, amt, conf, rcvd, hm1)
          hf_sid = Equal.trans(Maybe<&2, M.SendRec>, M.sends_find(sends, sid),
            Some{M.SRec{fid, fr, to, amt, conf, rcvd}}, Some{M.SRec{sid, fr, to, amt, conf, rcvd}},
            hm2, cong(Nat, Maybe<&2, M.SendRec>, fid, sid, x => Some{M.SRec{x, fr, to, amt, conf, rcvd}}, e_id))
          recv_preserves_total_conf(M.recv_check_confirmed(conf), accts, sends, nid, recv, sid, fr, to, amt, conf, rcvd, strict, hf_sid))

law recv_preserves_total_ht:
  for ht_ok: Bool
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +recv: Nat
  for +sid: Nat
  for +strict: Bool
  {M.ledger_total_value(M.lsr_ledger(M.ledger_recv_ht(ht_ok, accts, sends, nid, recv, sid, strict))) ==
   Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def recv_preserves_total_ht(ht_ok, accts, sends, nid, recv, sid, strict):
  match ht_ok:
    case False{}:
      {==}
    case True{}:
      recv_preserves_total_found(M.sends_find(sends, sid), accts, sends, nid, recv, sid, strict, {==})

law recv_preserves_total:
  for l: M.Ledger
  for +recv: Nat
  for +sid: Nat
  for +h: Nat
  for +strict: Bool
  {M.ledger_total_value(M.lsr_ledger(M.ledger_receive(l, recv, sid, h, strict))) == M.ledger_total_value(l) : Nat}

def recv_preserves_total(l, recv, sid, h, strict):
  match l:
    case M.Led{+accts, sends, nid}:
      recv_preserves_total_ht(M.recv_height_ok(h, M.accts_get_height(accts, recv)), accts, sends, nid, recv, sid, strict)

# --- Embedded receive value conservation (for deepened Law 1) ---

law accts_advance_refund_sum:
  for +accts: List<&2, M.Acct>
  for +recv: Nat
  {M.sum_balances(M.accts_advance_refund_height(accts, recv)) == M.sum_balances(accts) : Nat}

def accts_advance_refund_sum(accts, recv):
  Equal.trans(Nat,
    M.sum_balances(M.accts_credit_go(M.accts_credit_go(accts, recv, 0n, True{}), recv, 0n, True{})),
    M.sum_balances(M.accts_credit_go(accts, recv, 0n, True{})),
    M.sum_balances(accts),
    accts_credit_sum(M.accts_credit_go(accts, recv, 0n, True{}), recv, 0n, True{}),
    accts_credit_sum(accts, recv, 0n, True{}))

law emb_credit_zero_and_refund_sum:
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +recv: Nat
  for +sid: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +conf: Bool
  for hfind: {M.sends_find(sends, sid) == Some{M.SRec{sid, fr, to, amt, conf, False{}}} : Maybe<&2, M.SendRec>}
  {Nat.add(M.sum_balances(M.accts_credit_go(accts, recv, 0n, True{})),
     Nat.add(amt, M.sum_unreceived(M.sends_mark_received(sends, sid)))) ==
   Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def emb_credit_zero_and_refund_sum(accts, sends, recv, sid, fr, to, amt, conf, hfind):
  e_bal = accts_credit_sum(accts, recv, 0n, True{})
  e_snd = sends_mark_received_sum(sends, sid, fr, to, amt, conf, hfind)
  Equal.trans(Nat,
    Nat.add(M.sum_balances(M.accts_credit_go(accts, recv, 0n, True{})),
      Nat.add(amt, M.sum_unreceived(M.sends_mark_received(sends, sid)))),
    Nat.add(M.sum_balances(accts),
      Nat.add(amt, M.sum_unreceived(M.sends_mark_received(sends, sid)))),
    Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)),
    cong(Nat, Nat, M.sum_balances(M.accts_credit_go(accts, recv, 0n, True{})), M.sum_balances(accts),
      x => Nat.add(x, Nat.add(amt, M.sum_unreceived(M.sends_mark_received(sends, sid)))), e_bal),
    cong(Nat, Nat, Nat.add(amt, M.sum_unreceived(M.sends_mark_received(sends, sid))), M.sum_unreceived(sends),
      x => Nat.add(M.sum_balances(accts), x), e_snd))

law emb_refund_advance_and_sum:
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +recv: Nat
  for +sid: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +conf: Bool
  for hfind: {M.sends_find(sends, sid) == Some{M.SRec{sid, fr, to, amt, conf, False{}}} : Maybe<&2, M.SendRec>}
  {Nat.add(M.sum_balances(M.accts_advance_refund_height(accts, recv)),
     Nat.add(amt, M.sum_unreceived(M.sends_mark_received(sends, sid)))) ==
   Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def emb_refund_advance_and_sum(accts, sends, recv, sid, fr, to, amt, conf, hfind):
  e_bal = accts_advance_refund_sum(accts, recv)
  e_snd = sends_mark_received_sum(sends, sid, fr, to, amt, conf, hfind)
  Equal.trans(Nat,
    Nat.add(M.sum_balances(M.accts_advance_refund_height(accts, recv)),
      Nat.add(amt, M.sum_unreceived(M.sends_mark_received(sends, sid)))),
    Nat.add(M.sum_balances(accts),
      Nat.add(amt, M.sum_unreceived(M.sends_mark_received(sends, sid)))),
    Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)),
    cong(Nat, Nat, M.sum_balances(M.accts_advance_refund_height(accts, recv)), M.sum_balances(accts),
      x => Nat.add(x, Nat.add(amt, M.sum_unreceived(M.sends_mark_received(sends, sid)))), e_bal),
    cong(Nat, Nat, Nat.add(amt, M.sum_unreceived(M.sends_mark_received(sends, sid))), M.sum_unreceived(sends),
      x => Nat.add(M.sum_balances(accts), x), e_snd))

law emb_rollback_contract_preserves_total:
  for transfer_ok: Bool
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +recv: Nat
  for +sid: Nat
  for +fr: Nat
  for +to: Nat
  for +ap: Nat
  for +conf: Bool
  for hfind: {M.sends_find(sends, sid) == Some{M.SRec{sid, fr, to, 1n+ap, conf, False{}}} : Maybe<&2, M.SendRec>}
  {M.ledger_total_value(
     M.ledger_emb_apply_outcome(
       M.rollback_embedded_contract(transfer_ok, 1n+ap),
       accts, sends, nid, recv, fr, sid)) ==
   Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def emb_rollback_contract_preserves_total(transfer_ok, accts, sends, nid, recv, sid, fr, to, ap, conf, hfind):
  match transfer_ok:
    case True{}:
      emb_refund_advance_and_sum(accts, sends, recv, sid, fr, to, 1n+ap, conf, hfind)
    case False{}:
      {==}

law emb_rollback_preserves_total:
  for +amt: Nat
  for sender_is_emb: Bool
  for refund_spork: Bool
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +recv: Nat
  for +sid: Nat
  for +fr: Nat
  for +to: Nat
  for +conf: Bool
  for hfind: {M.sends_find(sends, sid) == Some{M.SRec{sid, fr, to, amt, conf, False{}}} : Maybe<&2, M.SendRec>}
  {M.ledger_total_value(
     M.ledger_emb_apply_outcome(
       M.rollback_embedded(refund_spork, sender_is_emb, amt),
       accts, sends, nid, recv, fr, sid)) ==
   Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def emb_rollback_preserves_total(amt, sender_is_emb, refund_spork, accts, sends, nid, recv, sid, fr, to, conf, hfind):
  match amt:
    case 0n:
      emb_credit_zero_and_refund_sum(accts, sends, recv, sid, fr, to, 0n, conf, hfind)
    case 1n+ap:
      match sender_is_emb:
        case False{}:
          emb_refund_advance_and_sum(accts, sends, recv, sid, fr, to, 1n+ap, conf, hfind)
        case True{}:
          emb_rollback_contract_preserves_total(
            M.rollback_contract_transfer_enabled(refund_spork),
            accts, sends, nid, recv, sid, fr, to, ap, conf, hfind)

law emb_after_deposit_preserves_total:
  for is_dep: Bool
  for data_empty: Bool
  for method_ok: Bool
  for refund_spork: Bool
  for sender_is_emb: Bool
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +recv: Nat
  for +sid: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +conf: Bool
  for hfind: {M.sends_find(sends, sid) == Some{M.SRec{sid, fr, to, amt, conf, False{}}} : Maybe<&2, M.SendRec>}
  {M.ledger_total_value(
     M.ledger_emb_apply_outcome(
       M.emb_recv_after_deposit(is_dep, refund_spork, sender_is_emb, data_empty, method_ok, amt),
       accts, sends, nid, recv, fr, sid)) ==
   Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def emb_after_deposit_preserves_total(is_dep, data_empty, method_ok, refund_spork, sender_is_emb, accts, sends, nid, recv, sid, fr, to, amt, conf, hfind):
  match is_dep data_empty method_ok:
    case True{} _ _:
      recv_preserves_total_already(False{}, accts, sends, nid, recv, sid, fr, to, amt, conf, hfind)
    case False{} True{} _:
      emb_rollback_preserves_total(amt, sender_is_emb, refund_spork, accts, sends, nid, recv, sid, fr, to, conf, hfind)
    case False{} False{} True{}:
      recv_preserves_total_already(False{}, accts, sends, nid, recv, sid, fr, to, amt, conf, hfind)
    case False{} False{} False{}:
      emb_rollback_preserves_total(amt, sender_is_emb, refund_spork, accts, sends, nid, recv, sid, fr, to, conf, hfind)

law emb_apply_ht_preserves_total:
  for ht_ok: Bool
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +recv: Nat
  for +sid: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +conf: Bool
  for +rsp: Bool
  for +semb: Bool
  for +demp: Bool
  for +mok: Bool
  for hfind: {M.sends_find(sends, sid) == Some{M.SRec{sid, fr, to, amt, conf, False{}}} : Maybe<&2, M.SendRec>}
  {M.ledger_total_value(
     M.ledger_emb_apply_ht(
       ht_ok,
       M.embedded_receive_outcome(rsp, semb, demp, mok, amt),
       accts, sends, nid, recv, fr, sid)) ==
   Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def emb_apply_ht_preserves_total(ht_ok, accts, sends, nid, recv, sid, fr, to, amt, conf, rsp, semb, demp, mok, hfind):
  match ht_ok:
    case False{}:
      {==}
    case True{}:
      emb_after_deposit_preserves_total(
        Bool.and(M.emb_empty_deposit_enabled(rsp), Bool.and(semb, demp)),
        demp, mok, rsp, semb, accts, sends, nid, recv, sid, fr, to, amt, conf, hfind)

law emb_recv_preserves_total_already:
  for already: Bool
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +recv: Nat
  for +sid: Nat
  for +h: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +conf: Bool
  for +rsp: Bool
  for +semb: Bool
  for +demp: Bool
  for +mok: Bool
  for hfind: {M.sends_find(sends, sid) == Some{M.SRec{sid, fr, to, amt, conf, already}} : Maybe<&2, M.SendRec>}
  {M.ledger_total_value(M.ledger_emb_recv_already(already, accts, sends, nid, recv, fr, sid, h, amt, rsp, semb, demp, mok)) ==
   Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def emb_recv_preserves_total_already(already, accts, sends, nid, recv, sid, h, fr, to, amt, conf, rsp, semb, demp, mok, hfind):
  match already:
    case True{}:
      {==}
    case False{}:
      emb_apply_ht_preserves_total(
        M.emb_parent_height_ok(h, M.accts_get_height(accts, recv),
          M.emb_outcome_height_delta(M.embedded_receive_outcome(rsp, semb, demp, mok, amt))),
        accts, sends, nid, recv, sid, fr, to, amt, conf, rsp, semb, demp, mok, hfind)

law emb_recv_preserves_total_addr:
  for addr_ok: Bool
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +recv: Nat
  for +sid: Nat
  for +h: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +conf: Bool
  for +rcvd: Bool
  for +rsp: Bool
  for +semb: Bool
  for +demp: Bool
  for +mok: Bool
  for hfind: {M.sends_find(sends, sid) == Some{M.SRec{sid, fr, to, amt, conf, rcvd}} : Maybe<&2, M.SendRec>}
  {M.ledger_total_value(M.ledger_emb_recv_addr(addr_ok, accts, sends, nid, recv, fr, sid, h, amt, rcvd, rsp, semb, demp, mok)) ==
   Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def emb_recv_preserves_total_addr(addr_ok, accts, sends, nid, recv, sid, h, fr, to, amt, conf, rcvd, rsp, semb, demp, mok, hfind):
  match addr_ok:
    case False{}:
      {==}
    case True{}:
      emb_recv_preserves_total_already(rcvd, accts, sends, nid, recv, sid, h, fr, to, amt, conf, rsp, semb, demp, mok, hfind)

law emb_recv_preserves_total_conf:
  for conf_ok: Bool
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +recv: Nat
  for +sid: Nat
  for +h: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +conf: Bool
  for +rcvd: Bool
  for +strict: Bool
  for +rsp: Bool
  for +semb: Bool
  for +demp: Bool
  for +mok: Bool
  for hfind: {M.sends_find(sends, sid) == Some{M.SRec{sid, fr, to, amt, conf, rcvd}} : Maybe<&2, M.SendRec>}
  {M.ledger_total_value(M.ledger_emb_recv_conf(conf_ok, accts, sends, nid, recv, fr, sid, h, to, amt, rcvd, strict, rsp, semb, demp, mok)) ==
   Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def emb_recv_preserves_total_conf(conf_ok, accts, sends, nid, recv, sid, h, fr, to, amt, conf, rcvd, strict, rsp, semb, demp, mok, hfind):
  match conf_ok:
    case False{}:
      {==}
    case True{}:
      emb_recv_preserves_total_addr(M.recv_addressee_ok(strict, recv, to), accts, sends, nid, recv, sid, h, fr, to, amt, conf, rcvd, rsp, semb, demp, mok, hfind)

law emb_recv_preserves_total_found:
  for ms: Maybe<&2, M.SendRec>
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +recv: Nat
  for +sid: Nat
  for +h: Nat
  for +strict: Bool
  for +rsp: Bool
  for +semb: Bool
  for +demp: Bool
  for +mok: Bool
  for hms: {M.sends_find(sends, sid) == ms : Maybe<&2, M.SendRec>}
  {M.ledger_total_value(M.ledger_emb_recv_found(ms, accts, sends, nid, recv, sid, h, strict, rsp, semb, demp, mok)) ==
   Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def emb_recv_preserves_total_found(ms, accts, sends, nid, recv, sid, h, strict, rsp, semb, demp, mok, hms):
  match ms:
    case None{}:
      {==}
    case Some{M.SRec{+fid, +fr, +to, +amt, +conf, +rcvd}}:
      dup_k(Maybe<&2, M.SendRec>, M.sends_find(sends, sid), Some{M.SRec{fid, fr, to, amt, conf, rcvd}},
        {M.ledger_total_value(M.ledger_emb_recv_conf(M.recv_check_confirmed(conf), accts, sends, nid, recv, fr, sid, h, to, amt, rcvd, strict, rsp, semb, demp, mok)) ==
         Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}, hms)(hm1 => hm2 =>
          e_id = sends_find_id_eq(sends, sid, fid, fr, to, amt, conf, rcvd, hm1)
          hf_sid = Equal.trans(Maybe<&2, M.SendRec>, M.sends_find(sends, sid),
            Some{M.SRec{fid, fr, to, amt, conf, rcvd}}, Some{M.SRec{sid, fr, to, amt, conf, rcvd}},
            hm2, cong(Nat, Maybe<&2, M.SendRec>, fid, sid, x => Some{M.SRec{x, fr, to, amt, conf, rcvd}}, e_id))
          emb_recv_preserves_total_conf(M.recv_check_confirmed(conf), accts, sends, nid, recv, sid, h, fr, to, amt, conf, rcvd, strict, rsp, semb, demp, mok, hf_sid))

law emb_recv_preserves_total:
  for l: M.Ledger
  for +recv: Nat
  for +sid: Nat
  for +h: Nat
  for +strict: Bool
  for +rsp: Bool
  for +semb: Bool
  for +demp: Bool
  for +mok: Bool
  {M.ledger_total_value(M.ledger_emb_receive(l, recv, sid, h, strict, rsp, semb, demp, mok)) == M.ledger_total_value(l) : Nat}

def emb_recv_preserves_total(l, recv, sid, h, strict, rsp, semb, demp, mok):
  match l:
    case M.Led{accts, +sends, nid}:
      emb_recv_preserves_total_found(
        M.sends_find(sends, sid),
        accts, sends, nid, recv, sid, h, strict, rsp, semb, demp, mok, {==})

# --- Receive-guard composition for Law 1 (no_value_created part b) ---

law recv_ok_already_guard:
  for already: Bool
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +recv: Nat
  for +sid: Nat
  for +h: Nat
  for +strict: Bool
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +conf: Bool
  for hht: {Nat.is_eq(h, 1n+M.accts_get_height(accts, recv)) == True{} : Bool}
  for hfind: {M.sends_find(sends, sid) == Some{M.SRec{sid, fr, to, amt, conf, already}} : Maybe<&2, M.SendRec>}
  for hconf: {conf == True{} : Bool}
  for haddr: {Bool.or(Bool.not(strict), Nat.is_eq(recv, to)) == True{} : Bool}
  for hok: {M.lsr_status(M.ledger_recv_already(already, accts, sends, nid, recv, sid, amt)) == M.LOk{} : M.LedgerStatus}
  {Nat.is_eq(h, 1n+M.accts_get_height(accts, recv)) == True{} : Bool}
  & {Bool.and(conf, Bool.and(Bool.not(already), Bool.or(Bool.not(strict), Nat.is_eq(recv, to)))) == True{} : Bool}
  & {M.acct_balance(M.lsr_ledger(M.ledger_recv_already(already, accts, sends, nid, recv, sid, amt)), recv) ==
     Nat.add(M.accts_get_bal(accts, recv), amt) : Nat}
  & {Nat.add(amt, M.sum_unreceived(M.ledger_sends(M.lsr_ledger(M.ledger_recv_already(already, accts, sends, nid, recv, sid, amt))))) ==
     M.sum_unreceived(sends) : Nat}
  & {M.ledger_total_value(M.lsr_ledger(M.ledger_recv_already(already, accts, sends, nid, recv, sid, amt))) ==
     Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def recv_ok_already_guard(already, accts, sends, nid, recv, sid, h, strict, fr, to, amt, conf, hht, hfind, hconf, haddr, hok):
  match already:
    case True{}:
      Arith.absurd(
        {Nat.is_eq(h, 1n+M.accts_get_height(accts, recv)) == True{} : Bool}
        & {Bool.and(conf, Bool.and(False{}, Bool.or(Bool.not(strict), Nat.is_eq(recv, to)))) == True{} : Bool}
        & {M.accts_get_bal(accts, recv) == Nat.add(M.accts_get_bal(accts, recv), amt) : Nat}
        & {Nat.add(amt, M.sum_unreceived(sends)) == M.sum_unreceived(sends) : Nat}
        & {Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) == Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat},
        lerr_ne_lok(M.LErrAlreadyReceived{}, hok))
    case False{}:
      dup_k(Maybe<&2, M.SendRec>, M.sends_find(sends, sid), Some{M.SRec{sid, fr, to, amt, conf, False{}}},
        {Nat.is_eq(h, 1n+M.accts_get_height(accts, recv)) == True{} : Bool}
        & {Bool.and(conf, Bool.and(True{}, Bool.or(Bool.not(strict), Nat.is_eq(recv, to)))) == True{} : Bool}
        & {M.accts_get_bal(M.accts_credit_go(accts, recv, amt, True{}), recv) == Nat.add(M.accts_get_bal(accts, recv), amt) : Nat}
        & {Nat.add(amt, M.sum_unreceived(M.sends_mark_received(sends, sid))) == M.sum_unreceived(sends) : Nat}
        & {M.ledger_total_value(M.Led{M.accts_credit_go(accts, recv, amt, True{}), M.sends_mark_received(sends, sid), nid}) ==
           Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat},
        hfind)(hf1 => hf2 =>
          hadm = Arith.bool_and_intro(conf, Bool.or(Bool.not(strict), Nat.is_eq(recv, to)), hconf, haddr)
          (hht,
            (hadm,
              (accts_credit_get_bal_same(accts, recv, amt),
                (sends_mark_received_sum(sends, sid, fr, to, amt, conf, hf1),
                 recv_preserves_total_already(False{}, accts, sends, nid, recv, sid, fr, to, amt, conf, hf2))))))

law recv_ok_addr_guard:
  for addr_ok: Bool
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +recv: Nat
  for +sid: Nat
  for +h: Nat
  for +strict: Bool
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +conf: Bool
  for +rcvd: Bool
  for hht: {Nat.is_eq(h, 1n+M.accts_get_height(accts, recv)) == True{} : Bool}
  for hfind: {M.sends_find(sends, sid) == Some{M.SRec{sid, fr, to, amt, conf, rcvd}} : Maybe<&2, M.SendRec>}
  for hconf: {conf == True{} : Bool}
  for haddr: {Bool.or(Bool.not(strict), Nat.is_eq(recv, to)) == addr_ok : Bool}
  for hok: {M.lsr_status(M.ledger_recv_addr(addr_ok, accts, sends, nid, recv, sid, amt, rcvd)) == M.LOk{} : M.LedgerStatus}
  {Nat.is_eq(h, 1n+M.accts_get_height(accts, recv)) == True{} : Bool}
  & {Bool.and(conf, Bool.and(Bool.not(rcvd), Bool.or(Bool.not(strict), Nat.is_eq(recv, to)))) == True{} : Bool}
  & {M.acct_balance(M.lsr_ledger(M.ledger_recv_addr(addr_ok, accts, sends, nid, recv, sid, amt, rcvd)), recv) ==
     Nat.add(M.accts_get_bal(accts, recv), amt) : Nat}
  & {Nat.add(amt, M.sum_unreceived(M.ledger_sends(M.lsr_ledger(M.ledger_recv_addr(addr_ok, accts, sends, nid, recv, sid, amt, rcvd))))) ==
     M.sum_unreceived(sends) : Nat}
  & {M.ledger_total_value(M.lsr_ledger(M.ledger_recv_addr(addr_ok, accts, sends, nid, recv, sid, amt, rcvd))) ==
     Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def recv_ok_addr_guard(addr_ok, accts, sends, nid, recv, sid, h, strict, fr, to, amt, conf, rcvd, hht, hfind, hconf, haddr, hok):
  match addr_ok:
    case False{}:
      Arith.absurd(
        {Nat.is_eq(h, 1n+M.accts_get_height(accts, recv)) == True{} : Bool}
        & {Bool.and(conf, Bool.and(Bool.not(rcvd), Bool.or(Bool.not(strict), Nat.is_eq(recv, to)))) == True{} : Bool}
        & {M.accts_get_bal(accts, recv) == Nat.add(M.accts_get_bal(accts, recv), amt) : Nat}
        & {Nat.add(amt, M.sum_unreceived(sends)) == M.sum_unreceived(sends) : Nat}
        & {Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) == Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat},
        lerr_ne_lok(M.LErrReceiverMismatch{}, hok))
    case True{}:
      recv_ok_already_guard(rcvd, accts, sends, nid, recv, sid, h, strict, fr, to, amt, conf, hht, hfind, hconf, haddr, hok)

law recv_ok_conf_guard:
  for conf_ok: Bool
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +recv: Nat
  for +sid: Nat
  for +h: Nat
  for +strict: Bool
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +conf: Bool
  for +rcvd: Bool
  for hht: {Nat.is_eq(h, 1n+M.accts_get_height(accts, recv)) == True{} : Bool}
  for hfind: {M.sends_find(sends, sid) == Some{M.SRec{sid, fr, to, amt, conf, rcvd}} : Maybe<&2, M.SendRec>}
  for hconf: {conf == conf_ok : Bool}
  for hok: {M.lsr_status(M.ledger_recv_conf(conf_ok, accts, sends, nid, recv, sid, to, amt, rcvd, strict)) == M.LOk{} : M.LedgerStatus}
  {Nat.is_eq(h, 1n+M.accts_get_height(accts, recv)) == True{} : Bool}
  & {Bool.and(conf, Bool.and(Bool.not(rcvd), Bool.or(Bool.not(strict), Nat.is_eq(recv, to)))) == True{} : Bool}
  & {M.acct_balance(M.lsr_ledger(M.ledger_recv_conf(conf_ok, accts, sends, nid, recv, sid, to, amt, rcvd, strict)), recv) ==
     Nat.add(M.accts_get_bal(accts, recv), amt) : Nat}
  & {Nat.add(amt, M.sum_unreceived(M.ledger_sends(M.lsr_ledger(M.ledger_recv_conf(conf_ok, accts, sends, nid, recv, sid, to, amt, rcvd, strict))))) ==
     M.sum_unreceived(sends) : Nat}
  & {M.ledger_total_value(M.lsr_ledger(M.ledger_recv_conf(conf_ok, accts, sends, nid, recv, sid, to, amt, rcvd, strict))) ==
     Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def recv_ok_conf_guard(conf_ok, accts, sends, nid, recv, sid, h, strict, fr, to, amt, conf, rcvd, hht, hfind, hconf, hok):
  match conf_ok:
    case False{}:
      Arith.absurd(
        {Nat.is_eq(h, 1n+M.accts_get_height(accts, recv)) == True{} : Bool}
        & {Bool.and(conf, Bool.and(Bool.not(rcvd), Bool.or(Bool.not(strict), Nat.is_eq(recv, to)))) == True{} : Bool}
        & {M.accts_get_bal(accts, recv) == Nat.add(M.accts_get_bal(accts, recv), amt) : Nat}
        & {Nat.add(amt, M.sum_unreceived(sends)) == M.sum_unreceived(sends) : Nat}
        & {Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) == Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat},
        lerr_ne_lok(M.LErrUnconfirmed{}, hok))
    case True{}:
      recv_ok_addr_guard(M.recv_addressee_ok(strict, recv, to), accts, sends, nid, recv, sid, h, strict, fr, to, amt, conf, rcvd, hht, hfind, hconf, {==}, hok)

law recv_ok_found_guard:
  for ms: Maybe<&2, M.SendRec>
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +recv: Nat
  for +sid: Nat
  for +h: Nat
  for +strict: Bool
  for hht: {Nat.is_eq(h, 1n+M.accts_get_height(accts, recv)) == True{} : Bool}
  for hms: {M.sends_find(sends, sid) == ms : Maybe<&2, M.SendRec>}
  for hok: {M.lsr_status(M.ledger_recv_found(ms, accts, sends, nid, recv, sid, strict)) == M.LOk{} : M.LedgerStatus}
  {Nat.is_eq(h, 1n+M.accts_get_height(accts, recv)) == True{} : Bool}
  & {M.maybe_send_admissible(ms, recv, strict) == True{} : Bool}
  & {M.acct_balance(M.lsr_ledger(M.ledger_recv_found(ms, accts, sends, nid, recv, sid, strict)), recv) ==
     Nat.add(M.accts_get_bal(accts, recv), M.maybe_send_amount(ms)) : Nat}
  & {Nat.add(M.maybe_send_amount(ms), M.sum_unreceived(M.ledger_sends(M.lsr_ledger(M.ledger_recv_found(ms, accts, sends, nid, recv, sid, strict))))) ==
     M.sum_unreceived(sends) : Nat}
  & {M.ledger_total_value(M.lsr_ledger(M.ledger_recv_found(ms, accts, sends, nid, recv, sid, strict))) ==
     Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def recv_ok_found_guard(ms, accts, sends, nid, recv, sid, h, strict, hht, hms, hok):
  match ms:
    case None{}:
      Arith.absurd(
        {Nat.is_eq(h, 1n+M.accts_get_height(accts, recv)) == True{} : Bool}
        & {False{} == True{} : Bool}
        & {M.accts_get_bal(accts, recv) == Nat.add(M.accts_get_bal(accts, recv), 0n) : Nat}
        & {Nat.add(0n, M.sum_unreceived(sends)) == M.sum_unreceived(sends) : Nat}
        & {Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) == Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat},
        lerr_ne_lok(M.LErrFromMissing{}, hok))
    case Some{M.SRec{+fid, +fr, +to, +amt, +conf, +rcvd}}:
      dup_k(Maybe<&2, M.SendRec>, M.sends_find(sends, sid), Some{M.SRec{fid, fr, to, amt, conf, rcvd}},
        {Nat.is_eq(h, 1n+M.accts_get_height(accts, recv)) == True{} : Bool}
        & {Bool.and(conf, Bool.and(Bool.not(rcvd), Bool.or(Bool.not(strict), Nat.is_eq(recv, to)))) == True{} : Bool}
        & {M.acct_balance(M.lsr_ledger(M.ledger_recv_conf(M.recv_check_confirmed(conf), accts, sends, nid, recv, sid, to, amt, rcvd, strict)), recv) ==
           Nat.add(M.accts_get_bal(accts, recv), amt) : Nat}
        & {Nat.add(amt, M.sum_unreceived(M.ledger_sends(M.lsr_ledger(M.ledger_recv_conf(M.recv_check_confirmed(conf), accts, sends, nid, recv, sid, to, amt, rcvd, strict))))) ==
           M.sum_unreceived(sends) : Nat}
        & {M.ledger_total_value(M.lsr_ledger(M.ledger_recv_conf(M.recv_check_confirmed(conf), accts, sends, nid, recv, sid, to, amt, rcvd, strict))) ==
           Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}, hms)(hm1 => hm2 =>
          e_id = sends_find_id_eq(sends, sid, fid, fr, to, amt, conf, rcvd, hm1)
          hf_sid = Equal.trans(Maybe<&2, M.SendRec>, M.sends_find(sends, sid),
            Some{M.SRec{fid, fr, to, amt, conf, rcvd}}, Some{M.SRec{sid, fr, to, amt, conf, rcvd}},
            hm2, cong(Nat, Maybe<&2, M.SendRec>, fid, sid, x => Some{M.SRec{x, fr, to, amt, conf, rcvd}}, e_id))
          recv_ok_conf_guard(M.recv_check_confirmed(conf), accts, sends, nid, recv, sid, h, strict, fr, to, amt, conf, rcvd, hht, hf_sid, {==}, hok))

law recv_ok_ht_guard:
  for ht_ok: Bool
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +recv: Nat
  for +sid: Nat
  for +h: Nat
  for +strict: Bool
  for hht: {Nat.is_eq(h, 1n+M.accts_get_height(accts, recv)) == ht_ok : Bool}
  for hok: {M.lsr_status(M.ledger_recv_ht(ht_ok, accts, sends, nid, recv, sid, strict)) == M.LOk{} : M.LedgerStatus}
  {Nat.is_eq(h, 1n+M.accts_get_height(accts, recv)) == True{} : Bool}
  & {M.maybe_send_admissible(M.sends_find(sends, sid), recv, strict) == True{} : Bool}
  & {M.acct_balance(M.lsr_ledger(M.ledger_recv_ht(ht_ok, accts, sends, nid, recv, sid, strict)), recv) ==
     Nat.add(M.accts_get_bal(accts, recv), M.maybe_send_amount(M.sends_find(sends, sid))) : Nat}
  & {Nat.add(M.maybe_send_amount(M.sends_find(sends, sid)), M.sum_unreceived(M.ledger_sends(M.lsr_ledger(M.ledger_recv_ht(ht_ok, accts, sends, nid, recv, sid, strict))))) ==
     M.sum_unreceived(sends) : Nat}
  & {M.ledger_total_value(M.lsr_ledger(M.ledger_recv_ht(ht_ok, accts, sends, nid, recv, sid, strict))) ==
     Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def recv_ok_ht_guard(ht_ok, accts, sends, nid, recv, sid, h, strict, hht, hok):
  match ht_ok:
    case False{}:
      Arith.absurd(
        {Nat.is_eq(h, 1n+M.accts_get_height(accts, recv)) == True{} : Bool}
        & {M.maybe_send_admissible(M.sends_find(sends, sid), recv, strict) == True{} : Bool}
        & {M.accts_get_bal(accts, recv) == Nat.add(M.accts_get_bal(accts, recv), M.maybe_send_amount(M.sends_find(sends, sid))) : Nat}
        & {Nat.add(M.maybe_send_amount(M.sends_find(sends, sid)), M.sum_unreceived(sends)) == M.sum_unreceived(sends) : Nat}
        & {Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) == Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat},
        lerr_ne_lok(M.LErrHeightContig{}, hok))
    case True{}:
      recv_ok_found_guard(M.sends_find(sends, sid), accts, sends, nid, recv, sid, h, strict, hht, {==}, hok)

law recv_ok_implies_guard_and_transfer:
  for l: M.Ledger
  for +recv: Nat
  for +sid: Nat
  for +h: Nat
  for +strict: Bool
  for hok: {M.lsr_status(M.ledger_receive(l, recv, sid, h, strict)) == M.LOk{} : M.LedgerStatus}
  {Nat.is_eq(h, 1n+M.acct_height(l, recv)) == True{} : Bool}
  & {M.maybe_send_admissible(M.find_send(l, sid), recv, strict) == True{} : Bool}
  & {M.acct_balance(M.lsr_ledger(M.ledger_receive(l, recv, sid, h, strict)), recv) ==
     Nat.add(M.acct_balance(l, recv), M.maybe_send_amount(M.find_send(l, sid))) : Nat}
  & {Nat.add(M.maybe_send_amount(M.find_send(l, sid)),
       M.sum_unreceived(M.ledger_sends(M.lsr_ledger(M.ledger_receive(l, recv, sid, h, strict))))) ==
     M.sum_unreceived(M.ledger_sends(l)) : Nat}
  & {M.ledger_total_value(M.lsr_ledger(M.ledger_receive(l, recv, sid, h, strict))) ==
     M.ledger_total_value(l) : Nat}

def recv_ok_implies_guard_and_transfer(l, recv, sid, h, strict, hok):
  match l:
    case M.Led{+accts, sends, nid}:
      recv_ok_ht_guard(M.recv_height_ok(h, M.accts_get_height(accts, recv)), accts, sends, nid, recv, sid, h, strict, {==}, hok)

law step_preserves_total:
  for step: M.LedgerStep
  for l: M.Ledger
  {M.ledger_total_value(M.apply_step(step, l)) == M.ledger_total_value(l) : Nat}

def step_preserves_total(step, l):
  match step:
    case M.StepSend{fr, to, amt, h}:
      send_preserves_total(l, fr, to, amt, h)
    case M.StepConfirm{ids}:
      confirm_preserves_total(l, ids)
    case M.StepReceive{recv, sid, h, strict}:
      recv_preserves_total(l, recv, sid, h, strict)
    case M.StepEmbReceive{recv, sid, h, strict, rsp, semb, demp, mok}:
      emb_recv_preserves_total(l, recv, sid, h, strict, rsp, semb, demp, mok)

law steps_preserves_total:
  for steps: List<&2, M.LedgerStep>
  for +l: M.Ledger
  {M.ledger_total_value(M.apply_steps(steps, l)) == M.ledger_total_value(l) : Nat}

def steps_preserves_total(steps, l):
  match steps:
    case Nil{}:
      {==}
    case +st <> +rest:
      Equal.trans(Nat,
        M.ledger_total_value(M.apply_steps(rest, M.apply_step(st, l))),
        M.ledger_total_value(M.apply_step(st, l)),
        M.ledger_total_value(l),
        steps_preserves_total(rest, M.apply_step(st, l)),
        step_preserves_total(st, l))

def Laws.no_value_created(l, step, steps, recv, sid, h, strict):
  (step_preserves_total(step, l),
    (steps_preserves_total(steps, l),
     hok => recv_ok_implies_guard_and_transfer(l, recv, sid, h, strict, hok)))

# --- Law 2: overspend_refused ---

def Laws.overspend_refused(l, from, to, amt, hlt):
  match l:
    case M.Led{+accts, sends, nid}:
      %sym_t(Nat.is_eq(1n+M.accts_get_height(accts, from), 1n+M.accts_get_height(accts, from)),
             Arith.nat_eq_refl(1n+M.accts_get_height(accts, from))) :
        {M.ledger_send_ht(_, accts, sends, nid, from, to, amt) ==
         M.LRes{M.LErrInsufficientBalance{}, M.Led{accts, sends, nid}} : M.LStepRes}
      h_not_le = Arith.nat_le_false_of_lt(M.accts_get_bal(accts, from), amt, hlt)
      %sym_f(Nat.is_le(amt, M.accts_get_bal(accts, from)), h_not_le) :
        {M.ledger_send_bal(_, accts, sends, nid, from, to, amt) ==
         M.LRes{M.LErrInsufficientBalance{}, M.Led{accts, sends, nid}} : M.LStepRes}
      {==}

# --- Law 3: send_debits_and_enqueues_unconfirmed ---

law accts_debit_get_bal_step:
  for hit: Bool
  for +ea: Nat
  for +eb: Nat
  for +eh: Nat
  for +amt: Nat
  for +rest: List<&2, M.Acct>
  for +a: Nat
  for hhit: {Nat.is_eq(ea, a) == hit : Bool}
  for ih: {M.accts_get_bal(M.accts_debit_go(rest, a, amt, True{}), a) == Nat.sub(M.accts_get_bal(rest, a), amt) : Nat}
  {M.accts_get_bal(M.accts_debit_step(hit, ea, eb, eh, amt, True{}, rest, M.accts_debit_go(rest, a, amt, True{})), a) ==
   Nat.sub(M.pick_nat(hit, eb, M.accts_get_bal(rest, a)), amt) : Nat}

def accts_debit_get_bal_step(hit, ea, eb, eh, amt, rest, a, hhit, ih):
  match hit:
    case True{}:
      %sym_t(Nat.is_eq(ea, a), hhit) :
        {M.pick_nat(_, Nat.sub(eb, amt), M.accts_get_bal(rest, a)) == Nat.sub(eb, amt) : Nat}
      {==}
    case False{}:
      %sym_f(Nat.is_eq(ea, a), hhit) :
        {M.pick_nat(_, eb, M.accts_get_bal(M.accts_debit_go(rest, a, amt, True{}), a)) ==
         Nat.sub(M.accts_get_bal(rest, a), amt) : Nat}
      ih

law accts_debit_get_bal:
  for xs: List<&2, M.Acct>
  for +a: Nat
  for +amt: Nat
  {M.accts_get_bal(M.accts_debit_go(xs, a, amt, True{}), a) == Nat.sub(M.accts_get_bal(xs, a), amt) : Nat}

def accts_debit_get_bal(xs, a, amt):
  match xs:
    case Nil{}:
      %sym_t(Nat.is_eq(a, a), Arith.nat_eq_refl(a)) :
        {M.pick_nat(_, 0n, 0n) == 0n : Nat}
      {==}
    case M.AcctRec{+ea, +eb, +eh} <> +rest:
      accts_debit_get_bal_step(Nat.is_eq(ea, a), ea, eb, eh, amt, rest, a, {==}, accts_debit_get_bal(rest, a, amt))

law accts_debit_get_height_step:
  for hit: Bool
  for +ea: Nat
  for +eb: Nat
  for +eh: Nat
  for +amt: Nat
  for +rest: List<&2, M.Acct>
  for +a: Nat
  for hhit: {Nat.is_eq(ea, a) == hit : Bool}
  for ih: {M.accts_get_height(M.accts_debit_go(rest, a, amt, True{}), a) == 1n+M.accts_get_height(rest, a) : Nat}
  {M.accts_get_height(M.accts_debit_step(hit, ea, eb, eh, amt, True{}, rest, M.accts_debit_go(rest, a, amt, True{})), a) ==
   1n+M.pick_nat(hit, eh, M.accts_get_height(rest, a)) : Nat}

def accts_debit_get_height_step(hit, ea, eb, eh, amt, rest, a, hhit, ih):
  match hit:
    case True{}:
      %sym_t(Nat.is_eq(ea, a), hhit) :
        {M.pick_nat(_, 1n+eh, M.accts_get_height(rest, a)) == 1n+eh : Nat}
      {==}
    case False{}:
      %sym_f(Nat.is_eq(ea, a), hhit) :
        {M.pick_nat(_, eh, M.accts_get_height(M.accts_debit_go(rest, a, amt, True{}), a)) ==
         1n+M.accts_get_height(rest, a) : Nat}
      ih

law accts_debit_get_height:
  for xs: List<&2, M.Acct>
  for +a: Nat
  for +amt: Nat
  {M.accts_get_height(M.accts_debit_go(xs, a, amt, True{}), a) == 1n+M.accts_get_height(xs, a) : Nat}

def accts_debit_get_height(xs, a, amt):
  match xs:
    case Nil{}:
      %sym_t(Nat.is_eq(a, a), Arith.nat_eq_refl(a)) :
        {M.pick_nat(_, 1n, 0n) == 1n : Nat}
      {==}
    case M.AcctRec{+ea, +eb, +eh} <> +rest:
      accts_debit_get_height_step(Nat.is_eq(ea, a), ea, eb, eh, amt, rest, a, {==}, accts_debit_get_height(rest, a, amt))

law send_ok_rewrite:
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +from: Nat
  for +to: Nat
  for +amt: Nat
  for hle: {Nat.is_le(amt, M.accts_get_bal(accts, from)) == True{} : Bool}
  {M.ledger_send(M.Led{accts, sends, nid}, from, to, amt, 1n+M.accts_get_height(accts, from)) ==
   M.LRes{M.LOk{}, M.Led{M.accts_debit_go(accts, from, amt, True{}), M.SRec{nid, from, to, amt, False{}, False{}} <> sends, 1n+nid}} : M.LStepRes}

def send_ok_rewrite(accts, sends, nid, from, to, amt, hle):
  %sym_t(Nat.is_eq(1n+M.accts_get_height(accts, from), 1n+M.accts_get_height(accts, from)),
         Arith.nat_eq_refl(1n+M.accts_get_height(accts, from))) :
    {M.ledger_send_ht(_, accts, sends, nid, from, to, amt) ==
     M.LRes{M.LOk{}, M.Led{M.accts_debit_go(accts, from, amt, True{}), M.SRec{nid, from, to, amt, False{}, False{}} <> sends, 1n+nid}} : M.LStepRes}
  %sym_t(Nat.is_le(amt, M.accts_get_bal(accts, from)), hle) :
    {M.ledger_send_bal(_, accts, sends, nid, from, to, amt) ==
     M.LRes{M.LOk{}, M.Led{M.accts_debit_go(accts, from, amt, True{}), M.SRec{nid, from, to, amt, False{}, False{}} <> sends, 1n+nid}} : M.LStepRes}
  {==}

law sends_find_head_self:
  for +nid: Nat
  for +from: Nat
  for +to: Nat
  for +amt: Nat
  for +conf: Bool
  for +rcvd: Bool
  for sends: List<&2, M.SendRec>
  {M.sends_find(M.SRec{nid, from, to, amt, conf, rcvd} <> sends, nid) ==
   Some{M.SRec{nid, from, to, amt, conf, rcvd}} : Maybe<&2, M.SendRec>}

def sends_find_head_self(nid, from, to, amt, conf, rcvd, sends):
  %sym_t(Nat.is_eq(nid, nid), Arith.nat_eq_refl(nid)) :
    {M.pick_maybe_send(_, M.SRec{nid, from, to, amt, conf, rcvd}, M.sends_find(sends, nid)) ==
     Some{M.SRec{nid, from, to, amt, conf, rcvd}} : Maybe<&2, M.SendRec>}
  {==}

def Laws.send_debits_and_enqueues_unconfirmed(l, from, to, amt, hle):
  match l:
    case M.Led{+accts, +sends, +nid}:
      +res_eq_rhs = {M.LRes{M.LOk{}, M.Led{M.accts_debit_go(accts, from, amt, True{}), M.SRec{nid, from, to, amt, False{}, False{}} <> sends, 1n+nid}} : M.LStepRes}
      +res = M.ledger_send(M.Led{accts, sends, nid}, from, to, amt, 1n+M.accts_get_height(accts, from))
      e_res = send_ok_rewrite(accts, sends, nid, from, to, amt, hle)
      dup_k(M.LStepRes, res, res_eq_rhs,
        {M.lsr_status(res) == M.LOk{} : M.LedgerStatus}
        & {M.acct_balance(M.lsr_ledger(res), from) == Nat.sub(M.accts_get_bal(accts, from), amt) : Nat}
        & {M.acct_height(M.lsr_ledger(res), from) == 1n+M.accts_get_height(accts, from) : Nat}
        & {M.find_send(M.lsr_ledger(res), nid) == Some{M.SRec{nid, from, to, amt, False{}, False{}}} : Maybe<&2, M.SendRec>},
        e_res)(e1 => e234 =>
          dup_k(M.LStepRes, res, res_eq_rhs,
            {M.lsr_status(res) == M.LOk{} : M.LedgerStatus}
            & {M.acct_balance(M.lsr_ledger(res), from) == Nat.sub(M.accts_get_bal(accts, from), amt) : Nat}
            & {M.acct_height(M.lsr_ledger(res), from) == 1n+M.accts_get_height(accts, from) : Nat}
            & {M.find_send(M.lsr_ledger(res), nid) == Some{M.SRec{nid, from, to, amt, False{}, False{}}} : Maybe<&2, M.SendRec>},
            e234)(e2 => e34 =>
              dup_k(M.LStepRes, res, res_eq_rhs,
                {M.lsr_status(res) == M.LOk{} : M.LedgerStatus}
                & {M.acct_balance(M.lsr_ledger(res), from) == Nat.sub(M.accts_get_bal(accts, from), amt) : Nat}
                & {M.acct_height(M.lsr_ledger(res), from) == 1n+M.accts_get_height(accts, from) : Nat}
                & {M.find_send(M.lsr_ledger(res), nid) == Some{M.SRec{nid, from, to, amt, False{}, False{}}} : Maybe<&2, M.SendRec>},
                e34)(e3 => e4 =>
                  (cong(M.LStepRes, M.LedgerStatus, res, res_eq_rhs, M.lsr_status, e1),
                    (Equal.trans(Nat, M.acct_balance(M.lsr_ledger(res), from), M.acct_balance(M.lsr_ledger(res_eq_rhs), from),
                       Nat.sub(M.accts_get_bal(accts, from), amt),
                       cong(M.LStepRes, Nat, res, res_eq_rhs, r => M.acct_balance(M.lsr_ledger(r), from), e2),
                       accts_debit_get_bal(accts, from, amt)),
                     (Equal.trans(Nat, M.acct_height(M.lsr_ledger(res), from), M.acct_height(M.lsr_ledger(res_eq_rhs), from),
                        1n+M.accts_get_height(accts, from),
                        cong(M.LStepRes, Nat, res, res_eq_rhs, r => M.acct_height(M.lsr_ledger(r), from), e3),
                        accts_debit_get_height(accts, from, amt)),
                      Equal.trans(Maybe<&2, M.SendRec>, M.find_send(M.lsr_ledger(res), nid), M.find_send(M.lsr_ledger(res_eq_rhs), nid),
                        Some{M.SRec{nid, from, to, amt, False{}, False{}}},
                        cong(M.LStepRes, Maybe<&2, M.SendRec>, res, res_eq_rhs, r => M.find_send(M.lsr_ledger(r), nid), e4),
                        sends_find_head_self(nid, from, to, amt, False{}, False{}, sends))))))))

# --- Law 4: account_chain_strict_height_contiguity ---

law send_height_contig_refused:
  for l: M.Ledger
  for +from: Nat
  for +to: Nat
  for +amt: Nat
  for +h: Nat
  for hne: {Nat.is_eq(h, 1n+M.acct_height(l, from)) == False{} : Bool}
  {M.ledger_send(l, from, to, amt, h) == M.LRes{M.LErrHeightContig{}, l} : M.LStepRes}

def send_height_contig_refused(l, from, to, amt, h, hne):
  match l:
    case M.Led{+accts, sends, nid}:
      %sym_f(Nat.is_eq(h, 1n+M.accts_get_height(accts, from)), hne) :
        {M.ledger_send_ht(_, accts, sends, nid, from, to, amt) == M.LRes{M.LErrHeightContig{}, M.Led{accts, sends, nid}} : M.LStepRes}
      {==}

law recv_height_contig_refused:
  for l: M.Ledger
  for +recv: Nat
  for +sid: Nat
  for +h: Nat
  for +strict: Bool
  for hne: {Nat.is_eq(h, 1n+M.acct_height(l, recv)) == False{} : Bool}
  {M.ledger_receive(l, recv, sid, h, strict) == M.LRes{M.LErrHeightContig{}, l} : M.LStepRes}

def recv_height_contig_refused(l, recv, sid, h, strict, hne):
  match l:
    case M.Led{+accts, sends, nid}:
      %sym_f(Nat.is_eq(h, 1n+M.accts_get_height(accts, recv)), hne) :
        {M.ledger_recv_ht(_, accts, sends, nid, recv, sid, strict) == M.LRes{M.LErrHeightContig{}, M.Led{accts, sends, nid}} : M.LStepRes}
      {==}

def Laws.account_chain_strict_height_contiguity(l, from, to, amt, recv, sid, h, strict):
  ((hne => send_height_contig_refused(l, from, to, amt, h, hne)),
   (hne => recv_height_contig_refused(l, recv, sid, h, strict, hne)))

# --- Law 5: receive_admission_iff ---

law recv_status_ok_iff_already:
  for already: Bool
  for accts: List<&2, M.Acct>
  for sends: List<&2, M.SendRec>
  for nid: Nat
  for recv: Nat
  for sid: Nat
  for amt: Nat
  {M.ledger_status_eq(M.lsr_status(M.ledger_recv_already(already, accts, sends, nid, recv, sid, amt)), M.LOk{}) ==
   Bool.and(Bool.not(already), True{}) : Bool}

def recv_status_ok_iff_already(already, accts, sends, nid, recv, sid, amt):
  match already:
    case True{}:
      {==}
    case False{}:
      {==}

law recv_status_ok_iff_addr:
  for addr_ok: Bool
  for accts: List<&2, M.Acct>
  for sends: List<&2, M.SendRec>
  for nid: Nat
  for recv: Nat
  for sid: Nat
  for amt: Nat
  for rcvd: Bool
  {M.ledger_status_eq(M.lsr_status(M.ledger_recv_addr(addr_ok, accts, sends, nid, recv, sid, amt, rcvd)), M.LOk{}) ==
   Bool.and(Bool.not(rcvd), addr_ok) : Bool}

def recv_status_ok_iff_addr(addr_ok, accts, sends, nid, recv, sid, amt, rcvd):
  match addr_ok:
    case False{}:
      Equal.sym(Bool, Bool.and(Bool.not(rcvd), False{}), False{}, bool_and_false_r(Bool.not(rcvd), False{}, {==}))
    case True{}:
      recv_status_ok_iff_already(rcvd, accts, sends, nid, recv, sid, amt)

law recv_status_ok_iff_conf:
  for conf_ok: Bool
  for accts: List<&2, M.Acct>
  for sends: List<&2, M.SendRec>
  for nid: Nat
  for +recv: Nat
  for sid: Nat
  for +to: Nat
  for amt: Nat
  for rcvd: Bool
  for +strict: Bool
  {M.ledger_status_eq(M.lsr_status(M.ledger_recv_conf(conf_ok, accts, sends, nid, recv, sid, to, amt, rcvd, strict)), M.LOk{}) ==
   Bool.and(conf_ok, Bool.and(Bool.not(rcvd), Bool.or(Bool.not(strict), Nat.is_eq(recv, to)))) : Bool}

def recv_status_ok_iff_conf(conf_ok, accts, sends, nid, recv, sid, to, amt, rcvd, strict):
  match conf_ok:
    case False{}:
      {==}
    case True{}:
      recv_status_ok_iff_addr(M.recv_addressee_ok(strict, recv, to), accts, sends, nid, recv, sid, amt, rcvd)

law recv_status_ok_iff_found:
  for ms: Maybe<&2, M.SendRec>
  for accts: List<&2, M.Acct>
  for sends: List<&2, M.SendRec>
  for nid: Nat
  for +recv: Nat
  for sid: Nat
  for +strict: Bool
  {M.ledger_status_eq(M.lsr_status(M.ledger_recv_found(ms, accts, sends, nid, recv, sid, strict)), M.LOk{}) ==
   M.maybe_send_admissible(ms, recv, strict) : Bool}

def recv_status_ok_iff_found(ms, accts, sends, nid, recv, sid, strict):
  match ms:
    case None{}:
      {==}
    case Some{M.SRec{_, _, to, amt, conf, rcvd}}:
      recv_status_ok_iff_conf(M.recv_check_confirmed(conf), accts, sends, nid, recv, sid, to, amt, rcvd, strict)

law recv_status_ok_iff_ht:
  for ht_ok: Bool
  for accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for nid: Nat
  for +recv: Nat
  for +sid: Nat
  for +strict: Bool
  {M.ledger_status_eq(M.lsr_status(M.ledger_recv_ht(ht_ok, accts, sends, nid, recv, sid, strict)), M.LOk{}) ==
   Bool.and(ht_ok, M.maybe_send_admissible(M.sends_find(sends, sid), recv, strict)) : Bool}

def recv_status_ok_iff_ht(ht_ok, accts, sends, nid, recv, sid, strict):
  match ht_ok:
    case False{}:
      {==}
    case True{}:
      recv_status_ok_iff_found(M.sends_find(sends, sid), accts, sends, nid, recv, sid, strict)

law recv_status_ok_iff:
  for l: M.Ledger
  for +recv: Nat
  for +sid: Nat
  for +h: Nat
  for +strict: Bool
  {M.ledger_status_eq(M.lsr_status(M.ledger_receive(l, recv, sid, h, strict)), M.LOk{}) ==
   M.recv_admitted_spec(l, recv, sid, h, strict) : Bool}

def recv_status_ok_iff(l, recv, sid, h, strict):
  match l:
    case M.Led{+accts, sends, nid}:
      recv_status_ok_iff_ht(M.recv_height_ok(h, M.accts_get_height(accts, recv)), accts, sends, nid, recv, sid, strict)

law recv_refused_unchanged_already:
  for already: Bool
  for accts: List<&2, M.Acct>
  for sends: List<&2, M.SendRec>
  for nid: Nat
  for recv: Nat
  for sid: Nat
  for amt: Nat
  for href: {Bool.and(Bool.not(already), True{}) == False{} : Bool}
  {M.lsr_ledger(M.ledger_recv_already(already, accts, sends, nid, recv, sid, amt)) == M.Led{accts, sends, nid} : M.Ledger}

def recv_refused_unchanged_already(already, accts, sends, nid, recv, sid, amt, href):
  match already:
    case True{}:
      {==}
    case False{}:
      Arith.absurd(
        {M.Led{M.accts_credit_go(accts, recv, amt, True{}), M.sends_mark_received(sends, sid), nid} == M.Led{accts, sends, nid} : M.Ledger},
        Arith.bool_true_ne_false(href))

law recv_refused_unchanged_addr:
  for addr_ok: Bool
  for accts: List<&2, M.Acct>
  for sends: List<&2, M.SendRec>
  for nid: Nat
  for recv: Nat
  for sid: Nat
  for amt: Nat
  for rcvd: Bool
  for href: {Bool.and(Bool.not(rcvd), addr_ok) == False{} : Bool}
  {M.lsr_ledger(M.ledger_recv_addr(addr_ok, accts, sends, nid, recv, sid, amt, rcvd)) == M.Led{accts, sends, nid} : M.Ledger}

def recv_refused_unchanged_addr(addr_ok, accts, sends, nid, recv, sid, amt, rcvd, href):
  match addr_ok:
    case False{}:
      {==}
    case True{}:
      recv_refused_unchanged_already(rcvd, accts, sends, nid, recv, sid, amt, href)

law recv_refused_unchanged_conf:
  for conf_ok: Bool
  for accts: List<&2, M.Acct>
  for sends: List<&2, M.SendRec>
  for nid: Nat
  for +recv: Nat
  for sid: Nat
  for +to: Nat
  for amt: Nat
  for rcvd: Bool
  for +strict: Bool
  for href: {Bool.and(conf_ok, Bool.and(Bool.not(rcvd), Bool.or(Bool.not(strict), Nat.is_eq(recv, to)))) == False{} : Bool}
  {M.lsr_ledger(M.ledger_recv_conf(conf_ok, accts, sends, nid, recv, sid, to, amt, rcvd, strict)) == M.Led{accts, sends, nid} : M.Ledger}

def recv_refused_unchanged_conf(conf_ok, accts, sends, nid, recv, sid, to, amt, rcvd, strict, href):
  match conf_ok:
    case False{}:
      {==}
    case True{}:
      recv_refused_unchanged_addr(M.recv_addressee_ok(strict, recv, to), accts, sends, nid, recv, sid, amt, rcvd, href)

law recv_refused_unchanged_found:
  for ms: Maybe<&2, M.SendRec>
  for accts: List<&2, M.Acct>
  for sends: List<&2, M.SendRec>
  for nid: Nat
  for +recv: Nat
  for sid: Nat
  for +strict: Bool
  for href: {M.maybe_send_admissible(ms, recv, strict) == False{} : Bool}
  {M.lsr_ledger(M.ledger_recv_found(ms, accts, sends, nid, recv, sid, strict)) == M.Led{accts, sends, nid} : M.Ledger}

def recv_refused_unchanged_found(ms, accts, sends, nid, recv, sid, strict, href):
  match ms:
    case None{}:
      {==}
    case Some{M.SRec{_, _, to, amt, conf, rcvd}}:
      recv_refused_unchanged_conf(M.recv_check_confirmed(conf), accts, sends, nid, recv, sid, to, amt, rcvd, strict, href)

law recv_refused_unchanged_ht:
  for ht_ok: Bool
  for accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for nid: Nat
  for +recv: Nat
  for +sid: Nat
  for +strict: Bool
  for href: {Bool.and(ht_ok, M.maybe_send_admissible(M.sends_find(sends, sid), recv, strict)) == False{} : Bool}
  {M.lsr_ledger(M.ledger_recv_ht(ht_ok, accts, sends, nid, recv, sid, strict)) == M.Led{accts, sends, nid} : M.Ledger}

def recv_refused_unchanged_ht(ht_ok, accts, sends, nid, recv, sid, strict, href):
  match ht_ok:
    case False{}:
      {==}
    case True{}:
      recv_refused_unchanged_found(M.sends_find(sends, sid), accts, sends, nid, recv, sid, strict, href)

law recv_refused_unchanged:
  for l: M.Ledger
  for +recv: Nat
  for +sid: Nat
  for +h: Nat
  for +strict: Bool
  for href: {M.recv_admitted_spec(l, recv, sid, h, strict) == False{} : Bool}
  {M.lsr_ledger(M.ledger_receive(l, recv, sid, h, strict)) == l : M.Ledger}

def recv_refused_unchanged(l, recv, sid, h, strict, href):
  match l:
    case M.Led{+accts, sends, nid}:
      recv_refused_unchanged_ht(M.recv_height_ok(h, M.accts_get_height(accts, recv)), accts, sends, nid, recv, sid, strict, href)

def set_rcvd_true(s: M.SendRec) -> Maybe<&2, M.SendRec>:
  match s:
    case M.SRec{i, f, t, a, c, _}:
      Some{M.SRec{i, f, t, a, c, True{}}}

law sends_find_after_mark_step:
  for hit: Bool
  for +eid: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +conf: Bool
  for +rcvd: Bool
  for +rest: List<&2, M.SendRec>
  for +sid: Nat
  for +f_fr: Nat
  for +f_to: Nat
  for +f_amt: Nat
  for +f_conf: Bool
  for +f_rcvd: Bool
  for hhit: {Nat.is_eq(eid, sid) == hit : Bool}
  for hfind: {M.pick_maybe_send(hit, M.SRec{eid, fr, to, amt, conf, rcvd}, M.sends_find(rest, sid)) ==
              Some{M.SRec{sid, f_fr, f_to, f_amt, f_conf, f_rcvd}} : Maybe<&2, M.SendRec>}
  for ih: ({M.sends_find(rest, sid) == Some{M.SRec{sid, f_fr, f_to, f_amt, f_conf, f_rcvd}} : Maybe<&2, M.SendRec>} ->
           {M.sends_find(M.sends_mark_received(rest, sid), sid) == Some{M.SRec{sid, f_fr, f_to, f_amt, f_conf, True{}}} : Maybe<&2, M.SendRec>})
  {M.sends_find(M.sends_mark_received_step(hit, eid, fr, to, amt, conf, rcvd, rest, M.sends_mark_received(rest, sid)), sid) ==
   Some{M.SRec{sid, f_fr, f_to, f_amt, f_conf, True{}}} : Maybe<&2, M.SendRec>}

def sends_find_after_mark_step(hit, eid, fr, to, amt, conf, rcvd, rest, sid, f_fr, f_to, f_amt, f_conf, f_rcvd, hhit, hfind, ih):
  match hit:
    case True{}:
      %sym_t(Nat.is_eq(eid, sid), hhit) :
        {M.pick_maybe_send(_, M.SRec{eid, fr, to, amt, conf, True{}}, M.sends_find(rest, sid)) ==
         Some{M.SRec{sid, f_fr, f_to, f_amt, f_conf, True{}}} : Maybe<&2, M.SendRec>}
      e_rec = some_send_inj(M.SRec{eid, fr, to, amt, conf, rcvd}, M.SRec{sid, f_fr, f_to, f_amt, f_conf, f_rcvd}, hfind)
      cong(M.SendRec, Maybe<&2, M.SendRec>,
        M.SRec{eid, fr, to, amt, conf, rcvd}, M.SRec{sid, f_fr, f_to, f_amt, f_conf, f_rcvd},
        set_rcvd_true, e_rec)
    case False{}:
      %sym_f(Nat.is_eq(eid, sid), hhit) :
        {M.pick_maybe_send(_, M.SRec{eid, fr, to, amt, conf, rcvd}, M.sends_find(M.sends_mark_received(rest, sid), sid)) ==
         Some{M.SRec{sid, f_fr, f_to, f_amt, f_conf, True{}}} : Maybe<&2, M.SendRec>}
      ih(hfind)

law sends_find_after_mark:
  for xs: List<&2, M.SendRec>
  for +sid: Nat
  for +f_fr: Nat
  for +f_to: Nat
  for +f_amt: Nat
  for +f_conf: Bool
  for +f_rcvd: Bool
  for hfind: {M.sends_find(xs, sid) == Some{M.SRec{sid, f_fr, f_to, f_amt, f_conf, f_rcvd}} : Maybe<&2, M.SendRec>}
  {M.sends_find(M.sends_mark_received(xs, sid), sid) == Some{M.SRec{sid, f_fr, f_to, f_amt, f_conf, True{}}} : Maybe<&2, M.SendRec>}

def sends_find_after_mark(xs, sid, f_fr, f_to, f_amt, f_conf, f_rcvd, hfind):
  match xs:
    case Nil{}:
      Arith.absurd({None{} == Some{M.SRec{sid, f_fr, f_to, f_amt, f_conf, True{}}} : Maybe<&2, M.SendRec>},
        none_ne_some_send(M.SRec{sid, f_fr, f_to, f_amt, f_conf, f_rcvd}, hfind))
    case M.SRec{+eid, +fr, +to, +amt, +conf, +rcvd} <> +rest:
      sends_find_after_mark_step(Nat.is_eq(eid, sid), eid, fr, to, amt, conf, rcvd, rest, sid, f_fr, f_to, f_amt, f_conf, f_rcvd, {==}, hfind,
        h => sends_find_after_mark(rest, sid, f_fr, f_to, f_amt, f_conf, f_rcvd, h))

law recv_already_exact:
  for l: M.Ledger
  for +recv: Nat
  for +sid: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +strict: Bool
  for hfind: {M.find_send(l, sid) == Some{M.SRec{sid, fr, to, amt, True{}, True{}}} : Maybe<&2, M.SendRec>}
  for haddr: {M.recv_addressee_ok(strict, recv, to) == True{} : Bool}
  {M.ledger_receive(l, recv, sid, 1n+M.acct_height(l, recv), strict) == M.LRes{M.LErrAlreadyReceived{}, l} : M.LStepRes}

def recv_already_exact(l, recv, sid, fr, to, amt, strict, hfind, haddr):
  match l:
    case M.Led{+accts, +sends, nid}:
      %sym_t(Nat.is_eq(1n+M.accts_get_height(accts, recv), 1n+M.accts_get_height(accts, recv)),
             Arith.nat_eq_refl(1n+M.accts_get_height(accts, recv))) :
        {M.ledger_recv_ht(_, accts, sends, nid, recv, sid, strict) == M.LRes{M.LErrAlreadyReceived{}, M.Led{accts, sends, nid}} : M.LStepRes}
      %Equal.sym(Maybe<&2, M.SendRec>, M.sends_find(sends, sid), Some{M.SRec{sid, fr, to, amt, True{}, True{}}}, hfind) :
        {M.ledger_recv_found(_, accts, sends, nid, recv, sid, strict) == M.LRes{M.LErrAlreadyReceived{}, M.Led{accts, sends, nid}} : M.LStepRes}
      %sym_t(M.recv_addressee_ok(strict, recv, to), haddr) :
        {M.ledger_recv_addr(_, accts, sends, nid, recv, sid, amt, True{}) == M.LRes{M.LErrAlreadyReceived{}, M.Led{accts, sends, nid}} : M.LStepRes}
      {==}

law recv_already_ledger_unchanged_addr:
  for addr_ok: Bool
  for accts: List<&2, M.Acct>
  for sends: List<&2, M.SendRec>
  for nid: Nat
  for recv: Nat
  for sid: Nat
  for amt: Nat
  {M.lsr_ledger(M.ledger_recv_addr(addr_ok, accts, sends, nid, recv, sid, amt, True{})) == M.Led{accts, sends, nid} : M.Ledger}

def recv_already_ledger_unchanged_addr(addr_ok, accts, sends, nid, recv, sid, amt):
  match addr_ok:
    case False{}:
      {==}
    case True{}:
      {==}

law recv_already_ledger_unchanged:
  for l: M.Ledger
  for +recv: Nat
  for +sid: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +strict: Bool
  for hfind: {M.find_send(l, sid) == Some{M.SRec{sid, fr, to, amt, True{}, True{}}} : Maybe<&2, M.SendRec>}
  {M.lsr_ledger(M.ledger_receive(l, recv, sid, 1n+M.acct_height(l, recv), strict)) == l : M.Ledger}

def recv_already_ledger_unchanged(l, recv, sid, fr, to, amt, strict, hfind):
  match l:
    case M.Led{+accts, +sends, nid}:
      %sym_t(Nat.is_eq(1n+M.accts_get_height(accts, recv), 1n+M.accts_get_height(accts, recv)),
             Arith.nat_eq_refl(1n+M.accts_get_height(accts, recv))) :
        {M.lsr_ledger(M.ledger_recv_ht(_, accts, sends, nid, recv, sid, strict)) == M.Led{accts, sends, nid} : M.Ledger}
      %Equal.sym(Maybe<&2, M.SendRec>, M.sends_find(sends, sid), Some{M.SRec{sid, fr, to, amt, True{}, True{}}}, hfind) :
        {M.lsr_ledger(M.ledger_recv_found(_, accts, sends, nid, recv, sid, strict)) == M.Led{accts, sends, nid} : M.Ledger}
      recv_already_ledger_unchanged_addr(M.recv_addressee_ok(strict, recv, to), accts, sends, nid, recv, sid, amt)

law recv_ok_rewrite:
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +recv: Nat
  for +sid: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +strict: Bool
  for hfind: {M.sends_find(sends, sid) == Some{M.SRec{sid, fr, to, amt, True{}, False{}}} : Maybe<&2, M.SendRec>}
  for haddr: {M.recv_addressee_ok(strict, recv, to) == True{} : Bool}
  {M.ledger_receive(M.Led{accts, sends, nid}, recv, sid, 1n+M.accts_get_height(accts, recv), strict) ==
   M.LRes{M.LOk{}, M.Led{M.accts_credit_go(accts, recv, amt, True{}), M.sends_mark_received(sends, sid), nid}} : M.LStepRes}

def recv_ok_rewrite(accts, sends, nid, recv, sid, fr, to, amt, strict, hfind, haddr):
  %sym_t(Nat.is_eq(1n+M.accts_get_height(accts, recv), 1n+M.accts_get_height(accts, recv)),
         Arith.nat_eq_refl(1n+M.accts_get_height(accts, recv))) :
    {M.ledger_recv_ht(_, accts, sends, nid, recv, sid, strict) ==
     M.LRes{M.LOk{}, M.Led{M.accts_credit_go(accts, recv, amt, True{}), M.sends_mark_received(sends, sid), nid}} : M.LStepRes}
  %Equal.sym(Maybe<&2, M.SendRec>, M.sends_find(sends, sid), Some{M.SRec{sid, fr, to, amt, True{}, False{}}}, hfind) :
    {M.ledger_recv_found(_, accts, sends, nid, recv, sid, strict) ==
     M.LRes{M.LOk{}, M.Led{M.accts_credit_go(accts, recv, amt, True{}), M.sends_mark_received(sends, sid), nid}} : M.LStepRes}
  %sym_t(M.recv_addressee_ok(strict, recv, to), haddr) :
    {M.ledger_recv_addr(_, accts, sends, nid, recv, sid, amt, False{}) ==
     M.LRes{M.LOk{}, M.Led{M.accts_credit_go(accts, recv, amt, True{}), M.sends_mark_received(sends, sid), nid}} : M.LStepRes}
  {==}

law receive_once_second:
  for l: M.Ledger
  for +recv1: Nat
  for +recv2: Nat
  for +sid: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +strict1: Bool
  for +strict2: Bool
  for hfind: {M.find_send(l, sid) == Some{M.SRec{sid, fr, to, amt, True{}, False{}}} : Maybe<&2, M.SendRec>}
  for haddr1: {M.recv_addressee_ok(strict1, recv1, to) == True{} : Bool}
  {M.lsr_ledger(M.ledger_receive(
     M.lsr_ledger(M.ledger_receive(l, recv1, sid, 1n+M.acct_height(l, recv1), strict1)),
     recv2, sid,
     1n+M.acct_height(M.lsr_ledger(M.ledger_receive(l, recv1, sid, 1n+M.acct_height(l, recv1), strict1)), recv2),
     strict2)) ==
   M.lsr_ledger(M.ledger_receive(l, recv1, sid, 1n+M.acct_height(l, recv1), strict1)) : M.Ledger}
  & ({M.recv_addressee_ok(strict2, recv2, to) == True{} : Bool} ->
     {M.ledger_receive(
        M.lsr_ledger(M.ledger_receive(l, recv1, sid, 1n+M.acct_height(l, recv1), strict1)),
        recv2, sid,
        1n+M.acct_height(M.lsr_ledger(M.ledger_receive(l, recv1, sid, 1n+M.acct_height(l, recv1), strict1)), recv2),
        strict2) ==
      M.LRes{M.LErrAlreadyReceived{},
        M.lsr_ledger(M.ledger_receive(l, recv1, sid, 1n+M.acct_height(l, recv1), strict1))} : M.LStepRes})

def receive_once_second(l, recv1, recv2, sid, fr, to, amt, strict1, strict2, hfind, haddr1):
  match l:
    case M.Led{+accts, +sends, +nid}:
      +l1 = M.lsr_ledger(M.ledger_receive(M.Led{accts, sends, nid}, recv1, sid, 1n+M.accts_get_height(accts, recv1), strict1))
      +l1_rhs = {M.Led{M.accts_credit_go(accts, recv1, amt, True{}), M.sends_mark_received(sends, sid), nid} : M.Ledger}
      dup_k(Maybe<&2, M.SendRec>, M.sends_find(sends, sid), Some{M.SRec{sid, fr, to, amt, True{}, False{}}},
        {M.lsr_ledger(M.ledger_receive(l1, recv2, sid, 1n+M.acct_height(l1, recv2), strict2)) == l1 : M.Ledger}
        & ({M.recv_addressee_ok(strict2, recv2, to) == True{} : Bool} ->
           {M.ledger_receive(l1, recv2, sid, 1n+M.acct_height(l1, recv2), strict2) == M.LRes{M.LErrAlreadyReceived{}, l1} : M.LStepRes}),
        hfind)(hf1 => hf2 =>
          e_l1 = cong(M.LStepRes, M.Ledger,
            M.ledger_receive(M.Led{accts, sends, nid}, recv1, sid, 1n+M.accts_get_height(accts, recv1), strict1),
            M.LRes{M.LOk{}, l1_rhs}, M.lsr_ledger,
            recv_ok_rewrite(accts, sends, nid, recv1, sid, fr, to, amt, strict1, hf1, haddr1))
          hfind1 = Equal.trans(Maybe<&2, M.SendRec>, M.find_send(l1, sid), M.find_send(l1_rhs, sid),
            Some{M.SRec{sid, fr, to, amt, True{}, True{}}},
            cong(M.Ledger, Maybe<&2, M.SendRec>, l1, l1_rhs, x => M.find_send(x, sid), e_l1),
            sends_find_after_mark(sends, sid, fr, to, amt, True{}, False{}, hf2))
          dup_k(Maybe<&2, M.SendRec>, M.find_send(l1, sid), Some{M.SRec{sid, fr, to, amt, True{}, True{}}},
            {M.lsr_ledger(M.ledger_receive(l1, recv2, sid, 1n+M.acct_height(l1, recv2), strict2)) == l1 : M.Ledger}
            & ({M.recv_addressee_ok(strict2, recv2, to) == True{} : Bool} ->
               {M.ledger_receive(l1, recv2, sid, 1n+M.acct_height(l1, recv2), strict2) == M.LRes{M.LErrAlreadyReceived{}, l1} : M.LStepRes}),
            hfind1)(h1 => h2 =>
              (recv_already_ledger_unchanged(l1, recv2, sid, fr, to, amt, strict2, h1),
               haddr2 => recv_already_exact(l1, recv2, sid, fr, to, amt, strict2, h2, haddr2))))

law recv_strict_mismatch:
  for l: M.Ledger
  for +recv: Nat
  for +sid: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +rcvd: Bool
  for hfind: {M.find_send(l, sid) == Some{M.SRec{sid, fr, to, amt, True{}, rcvd}} : Maybe<&2, M.SendRec>}
  for hne: {Nat.is_eq(recv, to) == False{} : Bool}
  {M.ledger_receive(l, recv, sid, 1n+M.acct_height(l, recv), True{}) == M.LRes{M.LErrReceiverMismatch{}, l} : M.LStepRes}

def recv_strict_mismatch(l, recv, sid, fr, to, amt, rcvd, hfind, hne):
  match l:
    case M.Led{+accts, +sends, nid}:
      %sym_t(Nat.is_eq(1n+M.accts_get_height(accts, recv), 1n+M.accts_get_height(accts, recv)),
             Arith.nat_eq_refl(1n+M.accts_get_height(accts, recv))) :
        {M.ledger_recv_ht(_, accts, sends, nid, recv, sid, True{}) == M.LRes{M.LErrReceiverMismatch{}, M.Led{accts, sends, nid}} : M.LStepRes}
      %Equal.sym(Maybe<&2, M.SendRec>, M.sends_find(sends, sid), Some{M.SRec{sid, fr, to, amt, True{}, rcvd}}, hfind) :
        {M.ledger_recv_found(_, accts, sends, nid, recv, sid, True{}) == M.LRes{M.LErrReceiverMismatch{}, M.Led{accts, sends, nid}} : M.LStepRes}
      %sym_f(Nat.is_eq(recv, to), hne) :
        {M.ledger_recv_addr(_, accts, sends, nid, recv, sid, amt, rcvd) == M.LRes{M.LErrReceiverMismatch{}, M.Led{accts, sends, nid}} : M.LStepRes}
      {==}

law gate_non_mainnet:
  for +chain_id: Nat
  for +frontier_h: Nat
  for +gate_h: Nat
  for hne: {Nat.is_eq(chain_id, 1n) == False{} : Bool}
  {M.strict_addressee_enforced(chain_id, frontier_h, gate_h) == True{} : Bool}

def gate_non_mainnet(chain_id, frontier_h, gate_h, hne):
  hf = bool_and_false_l(Nat.is_eq(chain_id, 1n), Nat.is_lt(frontier_h, gate_h), hne)
  cong(Bool, Bool, M.allow_receiver_mismatch(chain_id, frontier_h, gate_h), False{}, Bool.not, hf)

law gate_at_or_above:
  for +chain_id: Nat
  for +frontier_h: Nat
  for +gate_h: Nat
  for hge: {Nat.is_le(gate_h, frontier_h) == True{} : Bool}
  {M.strict_addressee_enforced(chain_id, frontier_h, gate_h) == True{} : Bool}

def gate_at_or_above(chain_id, frontier_h, gate_h, hge):
  hf = bool_and_false_r(Nat.is_eq(chain_id, 1n), Nat.is_lt(frontier_h, gate_h), Arith.nat_lt_false_of_le(frontier_h, gate_h, hge))
  cong(Bool, Bool, M.allow_receiver_mismatch(chain_id, frontier_h, gate_h), False{}, Bool.not, hf)

law gate_mainnet_below:
  for +chain_id: Nat
  for +frontier_h: Nat
  for +gate_h: Nat
  for h1: {Nat.is_eq(chain_id, 1n) == True{} : Bool}
  for hlt: {Nat.is_lt(frontier_h, gate_h) == True{} : Bool}
  {M.strict_addressee_enforced(chain_id, frontier_h, gate_h) == False{} : Bool}

def gate_mainnet_below(chain_id, frontier_h, gate_h, h1, hlt):
  ht = Arith.bool_and_intro(Nat.is_eq(chain_id, 1n), Nat.is_lt(frontier_h, gate_h), h1, hlt)
  cong(Bool, Bool, M.allow_receiver_mismatch(chain_id, frontier_h, gate_h), True{}, Bool.not, ht)

law recv_unconfirmed_exact:
  for l: M.Ledger
  for +recv: Nat
  for +sid: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +rcvd: Bool
  for +strict: Bool
  for hfind: {M.find_send(l, sid) == Some{M.SRec{sid, fr, to, amt, False{}, rcvd}} : Maybe<&2, M.SendRec>}
  {M.ledger_receive(l, recv, sid, 1n+M.acct_height(l, recv), strict) == M.LRes{M.LErrUnconfirmed{}, l} : M.LStepRes}

def recv_unconfirmed_exact(l, recv, sid, fr, to, amt, rcvd, strict, hfind):
  match l:
    case M.Led{+accts, +sends, nid}:
      %sym_t(Nat.is_eq(1n+M.accts_get_height(accts, recv), 1n+M.accts_get_height(accts, recv)),
             Arith.nat_eq_refl(1n+M.accts_get_height(accts, recv))) :
        {M.ledger_recv_ht(_, accts, sends, nid, recv, sid, strict) == M.LRes{M.LErrUnconfirmed{}, M.Led{accts, sends, nid}} : M.LStepRes}
      %Equal.sym(Maybe<&2, M.SendRec>, M.sends_find(sends, sid), Some{M.SRec{sid, fr, to, amt, False{}, rcvd}}, hfind) :
        {M.ledger_recv_found(_, accts, sends, nid, recv, sid, strict) == M.LRes{M.LErrUnconfirmed{}, M.Led{accts, sends, nid}} : M.LStepRes}
      {==}

law recv_missing_exact:
  for l: M.Ledger
  for +recv: Nat
  for +sid: Nat
  for +strict: Bool
  for hmiss: {M.find_send(l, sid) == None{} : Maybe<&2, M.SendRec>}
  {M.ledger_receive(l, recv, sid, 1n+M.acct_height(l, recv), strict) == M.LRes{M.LErrFromMissing{}, l} : M.LStepRes}

def recv_missing_exact(l, recv, sid, strict, hmiss):
  match l:
    case M.Led{+accts, +sends, nid}:
      %sym_t(Nat.is_eq(1n+M.accts_get_height(accts, recv), 1n+M.accts_get_height(accts, recv)),
             Arith.nat_eq_refl(1n+M.accts_get_height(accts, recv))) :
        {M.ledger_recv_ht(_, accts, sends, nid, recv, sid, strict) == M.LRes{M.LErrFromMissing{}, M.Led{accts, sends, nid}} : M.LStepRes}
      %Equal.sym(Maybe<&2, M.SendRec>, M.sends_find(sends, sid), None{}, hmiss) :
        {M.ledger_recv_found(_, accts, sends, nid, recv, sid, strict) == M.LRes{M.LErrFromMissing{}, M.Led{accts, sends, nid}} : M.LStepRes}
      {==}

def Laws.receive_admission_iff(l, recv, recv2, sid, h, chain_id, frontier_h, gate_h, strict, strict2, fr, to, amt, rcvd):
  (recv_status_ok_iff(l, recv, sid, h, M.strict_addressee_enforced(chain_id, frontier_h, gate_h)),
    ((href => recv_refused_unchanged(l, recv, sid, h, strict, href)),
     ((hne => gate_non_mainnet(chain_id, frontier_h, gate_h, hne)),
      ((hge => gate_at_or_above(chain_id, frontier_h, gate_h, hge)),
       ((h1 => hlt => gate_mainnet_below(chain_id, frontier_h, gate_h, h1, hlt)),
        ((hmiss => recv_missing_exact(l, recv, sid, strict, hmiss)),
         ((hfind => recv_unconfirmed_exact(l, recv, sid, fr, to, amt, rcvd, strict, hfind)),
          ((hfind => hne => recv_strict_mismatch(l, recv, sid, fr, to, amt, rcvd, hfind, hne)),
           ((hfind => haddr => recv_already_exact(l, recv, sid, fr, to, amt, strict, hfind, haddr)),
            (hfind => haddr => receive_once_second(l, recv, recv2, sid, fr, to, amt, strict, strict2, hfind, haddr)))))))))))

# --- Law 6: momentum_only_confirms ---

def set_conf_true(s: M.SendRec) -> Maybe<&2, M.SendRec>:
  match s:
    case M.SRec{i, f, t, a, _, r}:
      Some{M.SRec{i, f, t, a, True{}, r}}

law sends_find_after_confirm_step:
  for hit: Bool
  for +eid: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +conf: Bool
  for +rcvd: Bool
  for +rest: List<&2, M.SendRec>
  for +sid: Nat
  for +f_fr: Nat
  for +f_to: Nat
  for +f_amt: Nat
  for +f_conf: Bool
  for +f_rcvd: Bool
  for hhit: {Nat.is_eq(eid, sid) == hit : Bool}
  for hfind: {M.pick_maybe_send(hit, M.SRec{eid, fr, to, amt, conf, rcvd}, M.sends_find(rest, sid)) ==
              Some{M.SRec{sid, f_fr, f_to, f_amt, f_conf, f_rcvd}} : Maybe<&2, M.SendRec>}
  for ih: ({M.sends_find(rest, sid) == Some{M.SRec{sid, f_fr, f_to, f_amt, f_conf, f_rcvd}} : Maybe<&2, M.SendRec>} ->
           {M.sends_find(M.sends_confirm_one(rest, sid), sid) == Some{M.SRec{sid, f_fr, f_to, f_amt, True{}, f_rcvd}} : Maybe<&2, M.SendRec>})
  {M.sends_find(M.sends_confirm_step(hit, eid, fr, to, amt, conf, rcvd, rest, M.sends_confirm_one(rest, sid)), sid) ==
   Some{M.SRec{sid, f_fr, f_to, f_amt, True{}, f_rcvd}} : Maybe<&2, M.SendRec>}

def sends_find_after_confirm_step(hit, eid, fr, to, amt, conf, rcvd, rest, sid, f_fr, f_to, f_amt, f_conf, f_rcvd, hhit, hfind, ih):
  match hit:
    case True{}:
      %sym_t(Nat.is_eq(eid, sid), hhit) :
        {M.pick_maybe_send(_, M.SRec{eid, fr, to, amt, True{}, rcvd}, M.sends_find(rest, sid)) ==
         Some{M.SRec{sid, f_fr, f_to, f_amt, True{}, f_rcvd}} : Maybe<&2, M.SendRec>}
      e_rec = some_send_inj(M.SRec{eid, fr, to, amt, conf, rcvd}, M.SRec{sid, f_fr, f_to, f_amt, f_conf, f_rcvd}, hfind)
      cong(M.SendRec, Maybe<&2, M.SendRec>,
        M.SRec{eid, fr, to, amt, conf, rcvd}, M.SRec{sid, f_fr, f_to, f_amt, f_conf, f_rcvd}, set_conf_true, e_rec)
    case False{}:
      %sym_f(Nat.is_eq(eid, sid), hhit) :
        {M.pick_maybe_send(_, M.SRec{eid, fr, to, amt, conf, rcvd}, M.sends_find(M.sends_confirm_one(rest, sid), sid)) ==
         Some{M.SRec{sid, f_fr, f_to, f_amt, True{}, f_rcvd}} : Maybe<&2, M.SendRec>}
      ih(hfind)

law sends_find_after_confirm:
  for xs: List<&2, M.SendRec>
  for +sid: Nat
  for +f_fr: Nat
  for +f_to: Nat
  for +f_amt: Nat
  for +f_conf: Bool
  for +f_rcvd: Bool
  for hfind: {M.sends_find(xs, sid) == Some{M.SRec{sid, f_fr, f_to, f_amt, f_conf, f_rcvd}} : Maybe<&2, M.SendRec>}
  {M.sends_find(M.sends_confirm_one(xs, sid), sid) == Some{M.SRec{sid, f_fr, f_to, f_amt, True{}, f_rcvd}} : Maybe<&2, M.SendRec>}

def sends_find_after_confirm(xs, sid, f_fr, f_to, f_amt, f_conf, f_rcvd, hfind):
  match xs:
    case Nil{}:
      Arith.absurd({None{} == Some{M.SRec{sid, f_fr, f_to, f_amt, True{}, f_rcvd}} : Maybe<&2, M.SendRec>},
        none_ne_some_send(M.SRec{sid, f_fr, f_to, f_amt, f_conf, f_rcvd}, hfind))
    case M.SRec{+eid, +fr, +to, +amt, +conf, +rcvd} <> +rest:
      sends_find_after_confirm_step(Nat.is_eq(eid, sid), eid, fr, to, amt, conf, rcvd, rest, sid, f_fr, f_to, f_amt, f_conf, f_rcvd, {==}, hfind,
        h => sends_find_after_confirm(rest, sid, f_fr, f_to, f_amt, f_conf, f_rcvd, h))

def Laws.momentum_only_confirms(l, ids, a, sid, fr, to, amt, conf, rcvd):
  match l:
    case M.Led{+accts, +sends, nid}:
      ({==},
        ({==},
         (confirm_preserves_total(M.Led{accts, sends, nid}, ids),
          hfind => sends_find_after_confirm(sends, sid, fr, to, amt, conf, rcvd, hfind))))

# --- Law 7: receive_credits_addressee_and_advances_height ---

law accts_credit_get_other_step:
  for hit: Bool
  for +ea: Nat
  for +eb: Nat
  for +eh: Nat
  for +amt: Nat
  for +rest: List<&2, M.Acct>
  for +a: Nat
  for +other: Nat
  for hne: {Nat.is_eq(other, a) == False{} : Bool}
  for hhit: {Nat.is_eq(ea, a) == hit : Bool}
  for ih: ({M.accts_get_bal(M.accts_credit_go(rest, a, amt, True{}), other) == M.accts_get_bal(rest, other) : Nat}
           & {M.accts_get_height(M.accts_credit_go(rest, a, amt, True{}), other) == M.accts_get_height(rest, other) : Nat})
  {M.accts_get_bal(M.accts_credit_step(hit, ea, eb, eh, amt, True{}, rest, M.accts_credit_go(rest, a, amt, True{})), other) ==
   M.accts_get_bal(M.AcctRec{ea, eb, eh} <> rest, other) : Nat}
  & {M.accts_get_height(M.accts_credit_step(hit, ea, eb, eh, amt, True{}, rest, M.accts_credit_go(rest, a, amt, True{})), other) ==
     M.accts_get_height(M.AcctRec{ea, eb, eh} <> rest, other) : Nat}

def accts_credit_get_other_step(hit, ea, eb, eh, amt, rest, a, other, hne, hhit, ih):
  match hit:
    case True{}:
      ea_a = Arith.nat_eq_to_equal(ea, a, hhit)
      hne_ea = Equal.trans(Bool, Nat.is_eq(ea, other), Nat.is_eq(other, a), False{},
        Equal.trans(Bool, Nat.is_eq(ea, other), Nat.is_eq(a, other), Nat.is_eq(other, a),
          cong(Nat, Bool, ea, a, x => Nat.is_eq(x, other), ea_a), nat_eq_sym(a, other)),
        hne)
      %sym_f(Nat.is_eq(ea, other), hne_ea) :
        {M.pick_nat(_, Nat.add(eb, amt), M.accts_get_bal(rest, other)) == M.pick_nat(_, eb, M.accts_get_bal(rest, other)) : Nat}
        & {M.pick_nat(_, 1n+eh, M.accts_get_height(rest, other)) == M.pick_nat(_, eh, M.accts_get_height(rest, other)) : Nat}
      ({==}, {==})
    case False{}:
      pair_elim(
        {M.accts_get_bal(M.accts_credit_go(rest, a, amt, True{}), other) == M.accts_get_bal(rest, other) : Nat},
        {M.accts_get_height(M.accts_credit_go(rest, a, amt, True{}), other) == M.accts_get_height(rest, other) : Nat},
        {M.accts_get_bal(M.accts_credit_step(False{}, ea, eb, eh, amt, True{}, rest, M.accts_credit_go(rest, a, amt, True{})), other) ==
         M.accts_get_bal(M.AcctRec{ea, eb, eh} <> rest, other) : Nat}
        & {M.accts_get_height(M.accts_credit_step(False{}, ea, eb, eh, amt, True{}, rest, M.accts_credit_go(rest, a, amt, True{})), other) ==
           M.accts_get_height(M.AcctRec{ea, eb, eh} <> rest, other) : Nat},
        ih,
        ih_b => ih_h =>
          (cong(Nat, Nat, M.accts_get_bal(M.accts_credit_go(rest, a, amt, True{}), other), M.accts_get_bal(rest, other),
             x => M.pick_nat(Nat.is_eq(ea, other), eb, x), ih_b),
           cong(Nat, Nat, M.accts_get_height(M.accts_credit_go(rest, a, amt, True{}), other), M.accts_get_height(rest, other),
             x => M.pick_nat(Nat.is_eq(ea, other), eh, x), ih_h)))

law accts_credit_get_other:
  for xs: List<&2, M.Acct>
  for +a: Nat
  for +amt: Nat
  for +other: Nat
  for hne: {Nat.is_eq(other, a) == False{} : Bool}
  {M.accts_get_bal(M.accts_credit_go(xs, a, amt, True{}), other) == M.accts_get_bal(xs, other) : Nat}
  & {M.accts_get_height(M.accts_credit_go(xs, a, amt, True{}), other) == M.accts_get_height(xs, other) : Nat}

def accts_credit_get_other(xs, a, amt, other, hne):
  match xs:
    case Nil{}:
      hne_ao = Equal.trans(Bool, Nat.is_eq(a, other), Nat.is_eq(other, a), False{}, nat_eq_sym(a, other), hne)
      %sym_f(Nat.is_eq(a, other), hne_ao) :
        {M.pick_nat(_, amt, 0n) == 0n : Nat} & {M.pick_nat(_, 1n, 0n) == 0n : Nat}
      ({==}, {==})
    case M.AcctRec{+ea, +eb, +eh} <> +rest:
      dup_k(Bool, Nat.is_eq(other, a), False{},
        {M.accts_get_bal(M.accts_credit_go(M.AcctRec{ea, eb, eh} <> rest, a, amt, True{}), other) == M.accts_get_bal(M.AcctRec{ea, eb, eh} <> rest, other) : Nat}
        & {M.accts_get_height(M.accts_credit_go(M.AcctRec{ea, eb, eh} <> rest, a, amt, True{}), other) == M.accts_get_height(M.AcctRec{ea, eb, eh} <> rest, other) : Nat},
        hne)(hn1 => hn2 =>
          accts_credit_get_other_step(Nat.is_eq(ea, a), ea, eb, eh, amt, rest, a, other, hn1, {==},
            accts_credit_get_other(rest, a, amt, other, hn2)))

def Laws.receive_credits_addressee_and_advances_height(l, sid, fr, to, amt, other, hfind):
  match l:
    case M.Led{+accts, +sends, +nid}:
      +res = M.ledger_receive(M.Led{accts, sends, nid}, to, sid, 1n+M.accts_get_height(accts, to), True{})
      +res_rhs = {M.LRes{M.LOk{}, M.Led{M.accts_credit_go(accts, to, amt, True{}), M.sends_mark_received(sends, sid), nid}} : M.LStepRes}
      e_res = recv_ok_rewrite(accts, sends, nid, to, sid, fr, to, amt, True{}, hfind, Arith.nat_eq_refl(to))
      dup_k(M.LStepRes, res, res_rhs,
        {M.lsr_status(res) == M.LOk{} : M.LedgerStatus}
        & {M.acct_balance(M.lsr_ledger(res), to) == Nat.add(M.accts_get_bal(accts, to), amt) : Nat}
        & {M.acct_height(M.lsr_ledger(res), to) == 1n+M.accts_get_height(accts, to) : Nat}
        & ({Nat.is_eq(other, to) == False{} : Bool} ->
           {M.acct_balance(M.lsr_ledger(res), other) == M.accts_get_bal(accts, other) : Nat}
           & {M.acct_height(M.lsr_ledger(res), other) == M.accts_get_height(accts, other) : Nat}),
        e_res)(e1 => e234 =>
          dup_k(M.LStepRes, res, res_rhs,
            {M.lsr_status(res) == M.LOk{} : M.LedgerStatus}
            & {M.acct_balance(M.lsr_ledger(res), to) == Nat.add(M.accts_get_bal(accts, to), amt) : Nat}
            & {M.acct_height(M.lsr_ledger(res), to) == 1n+M.accts_get_height(accts, to) : Nat}
            & ({Nat.is_eq(other, to) == False{} : Bool} ->
               {M.acct_balance(M.lsr_ledger(res), other) == M.accts_get_bal(accts, other) : Nat}
               & {M.acct_height(M.lsr_ledger(res), other) == M.accts_get_height(accts, other) : Nat}),
            e234)(e2 => e34 =>
              dup_k(M.LStepRes, res, res_rhs,
                {M.lsr_status(res) == M.LOk{} : M.LedgerStatus}
                & {M.acct_balance(M.lsr_ledger(res), to) == Nat.add(M.accts_get_bal(accts, to), amt) : Nat}
                & {M.acct_height(M.lsr_ledger(res), to) == 1n+M.accts_get_height(accts, to) : Nat}
                & ({Nat.is_eq(other, to) == False{} : Bool} ->
                   {M.acct_balance(M.lsr_ledger(res), other) == M.accts_get_bal(accts, other) : Nat}
                   & {M.acct_height(M.lsr_ledger(res), other) == M.accts_get_height(accts, other) : Nat}),
                e34)(e3 => e4 =>
                  dup_k(M.LStepRes, res, res_rhs,
                    {M.lsr_status(res) == M.LOk{} : M.LedgerStatus}
                    & {M.acct_balance(M.lsr_ledger(res), to) == Nat.add(M.accts_get_bal(accts, to), amt) : Nat}
                    & {M.acct_height(M.lsr_ledger(res), to) == 1n+M.accts_get_height(accts, to) : Nat}
                    & ({Nat.is_eq(other, to) == False{} : Bool} ->
                       {M.acct_balance(M.lsr_ledger(res), other) == M.accts_get_bal(accts, other) : Nat}
                       & {M.acct_height(M.lsr_ledger(res), other) == M.accts_get_height(accts, other) : Nat}),
                    e4)(e4a => e4b =>
                      (cong(M.LStepRes, M.LedgerStatus, res, res_rhs, M.lsr_status, e1),
                        (Equal.trans(Nat, M.acct_balance(M.lsr_ledger(res), to), M.acct_balance(M.lsr_ledger(res_rhs), to),
                           Nat.add(M.accts_get_bal(accts, to), amt),
                           cong(M.LStepRes, Nat, res, res_rhs, r => M.acct_balance(M.lsr_ledger(r), to), e2),
                           accts_credit_get_bal_same(accts, to, amt)),
                         (Equal.trans(Nat, M.acct_height(M.lsr_ledger(res), to), M.acct_height(M.lsr_ledger(res_rhs), to),
                            1n+M.accts_get_height(accts, to),
                            cong(M.LStepRes, Nat, res, res_rhs, r => M.acct_height(M.lsr_ledger(r), to), e3),
                            accts_credit_get_height_same(accts, to, amt)),
                          hne =>
                            pair_elim(
                              {M.accts_get_bal(M.accts_credit_go(accts, to, amt, True{}), other) == M.accts_get_bal(accts, other) : Nat},
                              {M.accts_get_height(M.accts_credit_go(accts, to, amt, True{}), other) == M.accts_get_height(accts, other) : Nat},
                              {M.acct_balance(M.lsr_ledger(res), other) == M.accts_get_bal(accts, other) : Nat}
                              & {M.acct_height(M.lsr_ledger(res), other) == M.accts_get_height(accts, other) : Nat},
                              accts_credit_get_other(accts, to, amt, other, hne),
                              ob => oh =>
                                (Equal.trans(Nat, M.acct_balance(M.lsr_ledger(res), other), M.acct_balance(M.lsr_ledger(res_rhs), other),
                                   M.accts_get_bal(accts, other),
                                   cong(M.LStepRes, Nat, res, res_rhs, r => M.acct_balance(M.lsr_ledger(r), other), e4a), ob),
                                 Equal.trans(Nat, M.acct_height(M.lsr_ledger(res), other), M.acct_height(M.lsr_ledger(res_rhs), other),
                                   M.accts_get_height(accts, other),
                                   cong(M.LStepRes, Nat, res, res_rhs, r => M.acct_height(M.lsr_ledger(r), other), e4b), oh))))))))))

# =============================================================================
# Section 2: EmbeddedRefundSpork Deposit & Rollback Refund (Laws 13-16)
# =============================================================================

# Law 13: embedded_refund_spork_deposits_empty_contract_send
def Laws.embedded_refund_spork_deposits_empty_contract_send(method_ok, amt):
  {==}

# Law 14: pre_spork_empty_contract_refund_stalls_mailbox
def Laws.pre_spork_empty_contract_refund_stalls_mailbox(method_ok, ap):
  {==}

# Law 15: rollback_refunds_user_sender_both_eras
def Laws.rollback_refunds_user_sender_both_eras(refund_spork, data_empty, ap):
  match refund_spork data_empty:
    case False{} False{}:
      ({==}, {==})
    case False{} True{}:
      ({==}, {==})
    case True{} False{}:
      ({==}, {==})
    case True{} True{}:
      ({==}, {==})

# Law 16: rollback_refunds_embedded_sender_only_post_spork
def Laws.rollback_refunds_embedded_sender_only_post_spork(ap):
  ({==}, {==})

# =============================================================================
# Section 3: Token.Burn() Recovery Height Binary Search (Laws 17-19)
# =============================================================================

law nat_gt_eq_lt:
  for a: Nat
  for b: Nat
  {Nat.is_gt(a, b) == Nat.is_lt(b, a) : Bool}

def nat_gt_eq_lt(a, b):
  match a b:
    case 0n 0n:
      {==}
    case 0n 1n+bp:
      {==}
    case 1n+ap 0n:
      {==}
    case 1n+ap 1n+bp:
      nat_gt_eq_lt(ap, bp)

law spork_inactive_downward:
  for sp: M.SporkSchedule
  for +x: Nat
  for +y: Nat
  for hle: {Nat.is_le(x, y) == True{} : Bool}
  for hin: {M.spork_active_at(sp, y) == False{} : Bool}
  {M.spork_active_at(sp, x) == False{} : Bool}

def spork_inactive_downward_true(
  gt_y: Bool,
  +enf_h: Nat,
  +x: Nat,
  +y: Nat,
  hle: {Nat.is_le(x, y) == True{} : Bool},
  hgt_y: {Nat.is_gt(y, 1n) == gt_y : Bool},
  hin: {Bool.and(gt_y, Nat.is_le(enf_h, y)) == False{} : Bool}
) -> {Bool.and(Nat.is_gt(x, 1n), Nat.is_le(enf_h, x)) == False{} : Bool}:
  match gt_y:
    case False{}:
      # y <= 1 -> x <= y <= 1 -> not (x > 1)
      h_lt_y_f = Equal.trans(Bool, Nat.is_lt(1n, y), Nat.is_gt(y, 1n), False{},
        Equal.sym(Bool, Nat.is_gt(y, 1n), Nat.is_lt(1n, y), nat_gt_eq_lt(y, 1n)), hgt_y)
      h_y_le_1 = Arith.nat_lt_false_implies_le(1n, y, h_lt_y_f)
      h_x_le_1 = Arith.nat_le_trans(x, y, 1n, hle, h_y_le_1)
      h_gt_x_f = Equal.trans(Bool, Nat.is_gt(x, 1n), Nat.is_lt(1n, x), False{},
        nat_gt_eq_lt(x, 1n), Arith.nat_lt_false_of_le(1n, x, h_x_le_1))
      bool_and_false_l(Nat.is_gt(x, 1n), Nat.is_le(enf_h, x), h_gt_x_f)
    case True{}:
      # enf_h > y >= x -> enf_h > x -> Nat.is_le(enf_h, x) == False
      h_y_lt_enf = Arith.nat_le_false_implies_lt(enf_h, y, hin)
      h_x_lt_enf = Arith.nat_le_trans_lt(x, y, enf_h, hle, h_y_lt_enf)
      bool_and_false_r(Nat.is_gt(x, 1n), Nat.is_le(enf_h, x), Arith.nat_le_false_of_lt(x, enf_h, h_x_lt_enf))

def spork_inactive_downward(sp, x, y, hle, hin):
  match sp:
    case M.SporkSched{False{}, _}:
      {==}
    case M.SporkSched{True{}, enf_h}:
      spork_inactive_downward_true(Nat.is_gt(y, 1n), enf_h, x, y, hle, {==}, hin)

law bsearch_go_inv_step:
  for eq: Bool
  for mid_act: Bool
  for +fp: Nat
  for +sp: M.SporkSchedule
  for +lo: Nat
  for +hi: Nat
  for heq: {Nat.is_eq(lo, hi) == eq : Bool}
  for hma: {M.spork_active_at(sp, Nat.add(lo, Nat.div(Nat.sub(hi, lo), 2n))) == mid_act : Bool}
  for hle: {Nat.is_le(lo, hi) == True{} : Bool}
  for hspan: {Nat.is_le(Nat.sub(hi, lo), 1n+fp) == True{} : Bool}
  for hact: {M.spork_active_at(sp, hi) == True{} : Bool}
  for ih: (@+lo2: Nat -> @+hi2: Nat ->
           {Nat.is_le(lo2, hi2) == True{} : Bool} ->
           {Nat.is_le(Nat.sub(hi2, lo2), fp) == True{} : Bool} ->
           {M.spork_active_at(sp, hi2) == True{} : Bool} ->
           {Nat.is_le(lo2, M.bsearch_go(fp, sp, lo2, hi2)) == True{} : Bool}
           & {Nat.is_le(M.bsearch_go(fp, sp, lo2, hi2), hi2) == True{} : Bool}
           & {M.spork_active_at(sp, M.bsearch_go(fp, sp, lo2, hi2)) == True{} : Bool}
           & (@+x: Nat -> {Nat.is_le(lo2, x) == True{} : Bool} ->
              {Nat.is_lt(x, M.bsearch_go(fp, sp, lo2, hi2)) == True{} : Bool} ->
              {M.spork_active_at(sp, x) == False{} : Bool}))
  {Nat.is_le(lo, M.bsearch_choose(eq, mid_act, lo, Nat.add(lo, Nat.div(Nat.sub(hi, lo), 2n)), hi, lo2 => hi2 => M.bsearch_go(fp, sp, lo2, hi2))) == True{} : Bool}
  & {Nat.is_le(M.bsearch_choose(eq, mid_act, lo, Nat.add(lo, Nat.div(Nat.sub(hi, lo), 2n)), hi, lo2 => hi2 => M.bsearch_go(fp, sp, lo2, hi2)), hi) == True{} : Bool}
  & {M.spork_active_at(sp, M.bsearch_choose(eq, mid_act, lo, Nat.add(lo, Nat.div(Nat.sub(hi, lo), 2n)), hi, lo2 => hi2 => M.bsearch_go(fp, sp, lo2, hi2))) == True{} : Bool}
  & (@+x: Nat -> {Nat.is_le(lo, x) == True{} : Bool} ->
     {Nat.is_lt(x, M.bsearch_choose(eq, mid_act, lo, Nat.add(lo, Nat.div(Nat.sub(hi, lo), 2n)), hi, lo2 => hi2 => M.bsearch_go(fp, sp, lo2, hi2))) == True{} : Bool} ->
     {M.spork_active_at(sp, x) == False{} : Bool})

law bsearch_diff_pos:
  for +diff: Nat
  for +fp: Nat
  for +lo: Nat
  for +hi: Nat
  for ediff: {Nat.sub(hi, lo) == diff : Nat}
  for hlt: {Nat.is_lt(lo, hi) == True{} : Bool}
  for hle: {Nat.is_le(lo, hi) == True{} : Bool}
  for hspan: {Nat.is_le(diff, 1n+fp) == True{} : Bool}
  {Nat.is_le(Nat.div(diff, 2n), fp) == True{} : Bool}
  & {Nat.is_le(1n+Nat.add(lo, Nat.div(diff, 2n)), hi) == True{} : Bool}
  & {Nat.is_le(Nat.sub(hi, 1n+Nat.add(lo, Nat.div(diff, 2n))), fp) == True{} : Bool}

def bsearch_diff_pos(diff, fp, lo, hi, ediff, hlt, hle, hspan):
  match diff:
    case 0n:
      # hi == lo + 0 == lo contradicts lo < hi
      e_hi = Equal.trans(Nat, hi, Nat.add(lo, 0n), lo,
        Equal.trans(Nat, hi, Nat.add(lo, Nat.sub(hi, lo)), Nat.add(lo, 0n),
          Equal.sym(Nat, Nat.add(lo, Nat.sub(hi, lo)), hi, Arith.nat_le_add_sub(hi, lo, hle)),
          cong(Nat, Nat, Nat.sub(hi, lo), 0n, x => Nat.add(lo, x), ediff)),
        Arith.add_zero_r(lo))
      hlt_self = Equal.trans(Bool, Nat.is_lt(lo, lo), Nat.is_lt(lo, hi), True{},
        cong(Nat, Bool, lo, hi, x => Nat.is_lt(lo, x), Equal.sym(Nat, hi, lo, e_hi)), hlt)
      Arith.absurd(
        {Nat.is_le(0n, fp) == True{} : Bool}
        & {Nat.is_le(1n+Nat.add(lo, 0n), hi) == True{} : Bool}
        & {Nat.is_le(Nat.sub(hi, 1n+Nat.add(lo, 0n)), fp) == True{} : Bool},
        Arith.nat_lt_not_le(lo, lo, hlt_self, Arith.nat_le_refl(lo)))
    case 1n+dp:
      +half = Nat.div(1n+dp, 2n)
      # lo + (1 + dp) == hi
      e_lo_diff = Equal.trans(Nat, Nat.add(lo, 1n+dp), Nat.add(lo, Nat.sub(hi, lo)), hi,
        cong(Nat, Nat, 1n+dp, Nat.sub(hi, lo), x => Nat.add(lo, x), Equal.sym(Nat, Nat.sub(hi, lo), 1n+dp, ediff)),
        Arith.nat_le_add_sub(hi, lo, hle))
      dup_k(Bool, Nat.is_le(dp, fp), True{},
        {Nat.is_le(half, fp) == True{} : Bool}
        & {Nat.is_le(1n+Nat.add(lo, half), hi) == True{} : Bool}
        & {Nat.is_le(Nat.sub(hi, 1n+Nat.add(lo, half)), fp) == True{} : Bool},
        hspan)(hsp1 => hsp2 =>
          dup_k(Nat, Nat.add(lo, 1n+dp), hi,
            {Nat.is_le(half, fp) == True{} : Bool}
            & {Nat.is_le(1n+Nat.add(lo, half), hi) == True{} : Bool}
            & {Nat.is_le(Nat.sub(hi, 1n+Nat.add(lo, half)), fp) == True{} : Bool},
            e_lo_diff)(e_ld1 => e_ld2 =>
              h_half_le_fp = Arith.nat_le_trans(half, dp, fp, half_le_pred(dp), hsp1)
              # 1 + (lo + half) == lo + (1 + half) <= lo + (1 + dp) == hi
              h_1mid_le_hi = Equal.trans(Bool, Nat.is_le(1n+Nat.add(lo, half), hi), Nat.is_le(Nat.add(lo, 1n+half), Nat.add(lo, 1n+dp)), True{},
                Equal.trans(Bool, Nat.is_le(1n+Nat.add(lo, half), hi), Nat.is_le(Nat.add(lo, 1n+half), hi), Nat.is_le(Nat.add(lo, 1n+half), Nat.add(lo, 1n+dp)),
                  cong(Nat, Bool, 1n+Nat.add(lo, half), Nat.add(lo, 1n+half), x => Nat.is_le(x, hi),
                    Equal.sym(Nat, Nat.add(lo, 1n+half), 1n+Nat.add(lo, half), Arith.add_succ_r(lo, half))),
                  cong(Nat, Bool, hi, Nat.add(lo, 1n+dp), x => Nat.is_le(Nat.add(lo, 1n+half), x),
                    Equal.sym(Nat, Nat.add(lo, 1n+dp), hi, e_ld1))),
                Arith.nat_add_le_compat_l(lo, 1n+half, 1n+dp, half_le_pred(dp)))
              # hi - (1 + (lo + half)) == (lo + (1 + dp)) - (lo + (1 + half)) == (1 + dp) - (1 + half) == dp - half <= dp <= fp
              e_rspan = Equal.trans(Nat,
                Nat.sub(hi, 1n+Nat.add(lo, half)),
                Nat.sub(Nat.add(lo, 1n+dp), Nat.add(lo, 1n+half)),
                Nat.sub(dp, half),
                Equal.trans(Nat,
                  Nat.sub(hi, 1n+Nat.add(lo, half)),
                  Nat.sub(Nat.add(lo, 1n+dp), 1n+Nat.add(lo, half)),
                  Nat.sub(Nat.add(lo, 1n+dp), Nat.add(lo, 1n+half)),
                  cong(Nat, Nat, hi, Nat.add(lo, 1n+dp), x => Nat.sub(x, 1n+Nat.add(lo, half)),
                    Equal.sym(Nat, Nat.add(lo, 1n+dp), hi, e_ld2)),
                  cong(Nat, Nat, 1n+Nat.add(lo, half), Nat.add(lo, 1n+half), x => Nat.sub(Nat.add(lo, 1n+dp), x),
                    Equal.sym(Nat, Nat.add(lo, 1n+half), 1n+Nat.add(lo, half), Arith.add_succ_r(lo, half)))),
                add_sub_assoc_r(lo, 1n+dp, 1n+half, half_le_pred(dp)))
              h_rspan = Equal.trans(Bool, Nat.is_le(Nat.sub(hi, 1n+Nat.add(lo, half)), fp), Nat.is_le(Nat.sub(dp, half), fp), True{},
                cong(Nat, Bool, Nat.sub(hi, 1n+Nat.add(lo, half)), Nat.sub(dp, half), x => Nat.is_le(x, fp), e_rspan),
                Arith.nat_le_trans(Nat.sub(dp, half), dp, fp, nat_sub_le_self(dp, half), hsp2))
              (h_half_le_fp, (h_1mid_le_hi, h_rspan))))

law bsearch_right_min:
  for is_ge: Bool
  for +sp: M.SporkSchedule
  for +lo: Nat
  for +mid: Nat
  for +r: Nat
  for +x: Nat
  for hge_eq: {Nat.is_le(1n+mid, x) == is_ge : Bool}
  for hma: {M.spork_active_at(sp, mid) == False{} : Bool}
  for hx_lt: {Nat.is_lt(x, r) == True{} : Bool}
  for ihr: ({Nat.is_le(1n+mid, x) == True{} : Bool} -> {Nat.is_lt(x, r) == True{} : Bool} -> {M.spork_active_at(sp, x) == False{} : Bool})
  {M.spork_active_at(sp, x) == False{} : Bool}

def bsearch_right_min(is_ge, sp, lo, mid, r, x, hge_eq, hma, hx_lt, ihr):
  match is_ge:
    case True{}:
      ihr(hge_eq, hx_lt)
    case False{}:
      h_x_lt_1mid = Arith.nat_le_false_implies_lt(1n+mid, x, hge_eq)
      h_x_le_mid = Equal.trans(Bool, Nat.is_le(x, mid), Nat.is_lt(x, 1n+mid), True{},
        Equal.sym(Bool, Nat.is_lt(x, 1n+mid), Nat.is_le(x, mid), Arith.nat_lt_succ_le(x, mid)), h_x_lt_1mid)
      spork_inactive_downward(sp, x, mid, h_x_le_mid, hma)

def bsearch_go_inv_step(eq, mid_act, fp, sp, lo, hi, heq, hma, hle, hspan, hact, ih):
  match eq mid_act:
    case True{} _:
      e_lo_hi = Arith.nat_eq_to_equal(lo, hi, heq)
      (Arith.nat_le_refl(lo),
        (hle,
         (Equal.trans(Bool, M.spork_active_at(sp, lo), M.spork_active_at(sp, hi), True{},
            cong(Nat, Bool, lo, hi, x => M.spork_active_at(sp, x), e_lo_hi), hact),
          x => hge => hlt => Arith.absurd({M.spork_active_at(sp, x) == False{} : Bool}, Arith.nat_lt_not_le(x, lo, hlt, hge)))))
    case False{} True{}:
      +diff = Nat.sub(hi, lo)
      +half = Nat.div(diff, 2n)
      +mid = Nat.add(lo, half)
      dup_k(Bool, Nat.is_le(lo, hi), True{},
        {Nat.is_le(lo, M.bsearch_go(fp, sp, lo, mid)) == True{} : Bool}
        & {Nat.is_le(M.bsearch_go(fp, sp, lo, mid), hi) == True{} : Bool}
        & {M.spork_active_at(sp, M.bsearch_go(fp, sp, lo, mid)) == True{} : Bool}
        & (@+x: Nat -> {Nat.is_le(lo, x) == True{} : Bool} -> {Nat.is_lt(x, M.bsearch_go(fp, sp, lo, mid)) == True{} : Bool} -> {M.spork_active_at(sp, x) == False{} : Bool}),
        hle)(hle1 => hle2 =>
          triple_elim(
            {Nat.is_le(half, fp) == True{} : Bool},
            {Nat.is_le(1n+mid, hi) == True{} : Bool},
            {Nat.is_le(Nat.sub(hi, 1n+mid), fp) == True{} : Bool},
            {Nat.is_le(lo, M.bsearch_go(fp, sp, lo, mid)) == True{} : Bool}
            & {Nat.is_le(M.bsearch_go(fp, sp, lo, mid), hi) == True{} : Bool}
            & {M.spork_active_at(sp, M.bsearch_go(fp, sp, lo, mid)) == True{} : Bool}
            & (@+x: Nat -> {Nat.is_le(lo, x) == True{} : Bool} -> {Nat.is_lt(x, M.bsearch_go(fp, sp, lo, mid)) == True{} : Bool} -> {M.spork_active_at(sp, x) == False{} : Bool}),
            bsearch_diff_pos(diff, fp, lo, hi, {==}, nat_lt_of_le_neq(lo, hi, hle1, heq), hle2, hspan),
            h_half_le_fp => h_1mid_le_hi => _ =>
              h_mid_le_hi = Arith.nat_le_trans(mid, 1n+mid, hi, Arith.nat_lt_implies_le(mid, 1n+mid, Arith.nat_lt_succ_self(mid)), h_1mid_le_hi)
              h_lspan = Equal.trans(Bool, Nat.is_le(Nat.sub(mid, lo), fp), Nat.is_le(half, fp), True{},
                cong(Nat, Bool, Nat.sub(mid, lo), half, x => Nat.is_le(x, fp), Arith.add_sub_cancel_l(lo, half)),
                h_half_le_fp)
              quad_elim(
                {Nat.is_le(lo, M.bsearch_go(fp, sp, lo, mid)) == True{} : Bool},
                {Nat.is_le(M.bsearch_go(fp, sp, lo, mid), mid) == True{} : Bool},
                {M.spork_active_at(sp, M.bsearch_go(fp, sp, lo, mid)) == True{} : Bool},
                (@+x: Nat -> {Nat.is_le(lo, x) == True{} : Bool} -> {Nat.is_lt(x, M.bsearch_go(fp, sp, lo, mid)) == True{} : Bool} -> {M.spork_active_at(sp, x) == False{} : Bool}),
                {Nat.is_le(lo, M.bsearch_go(fp, sp, lo, mid)) == True{} : Bool}
                & {Nat.is_le(M.bsearch_go(fp, sp, lo, mid), hi) == True{} : Bool}
                & {M.spork_active_at(sp, M.bsearch_go(fp, sp, lo, mid)) == True{} : Bool}
                & (@+x: Nat -> {Nat.is_le(lo, x) == True{} : Bool} -> {Nat.is_lt(x, M.bsearch_go(fp, sp, lo, mid)) == True{} : Bool} -> {M.spork_active_at(sp, x) == False{} : Bool}),
                ih(lo, mid, Arith.nat_le_add_r(lo, half), h_lspan, hma),
                ih_lo => ih_hi => ih_act => ih_min =>
                  (ih_lo,
                    (Arith.nat_le_trans(M.bsearch_go(fp, sp, lo, mid), mid, hi, ih_hi, h_mid_le_hi),
                     (ih_act, ih_min))))))
    case False{} False{}:
      +diff = Nat.sub(hi, lo)
      +half = Nat.div(diff, 2n)
      +mid = Nat.add(lo, half)
      dup_k(Bool, Nat.is_le(lo, hi), True{},
        {Nat.is_le(lo, M.bsearch_go(fp, sp, 1n+mid, hi)) == True{} : Bool}
        & {Nat.is_le(M.bsearch_go(fp, sp, 1n+mid, hi), hi) == True{} : Bool}
        & {M.spork_active_at(sp, M.bsearch_go(fp, sp, 1n+mid, hi)) == True{} : Bool}
        & (@+x: Nat -> {Nat.is_le(lo, x) == True{} : Bool} -> {Nat.is_lt(x, M.bsearch_go(fp, sp, 1n+mid, hi)) == True{} : Bool} -> {M.spork_active_at(sp, x) == False{} : Bool}),
        hle)(hle1 => hle2 =>
          triple_elim(
            {Nat.is_le(half, fp) == True{} : Bool},
            {Nat.is_le(1n+mid, hi) == True{} : Bool},
            {Nat.is_le(Nat.sub(hi, 1n+mid), fp) == True{} : Bool},
            {Nat.is_le(lo, M.bsearch_go(fp, sp, 1n+mid, hi)) == True{} : Bool}
            & {Nat.is_le(M.bsearch_go(fp, sp, 1n+mid, hi), hi) == True{} : Bool}
            & {M.spork_active_at(sp, M.bsearch_go(fp, sp, 1n+mid, hi)) == True{} : Bool}
            & (@+x: Nat -> {Nat.is_le(lo, x) == True{} : Bool} -> {Nat.is_lt(x, M.bsearch_go(fp, sp, 1n+mid, hi)) == True{} : Bool} -> {M.spork_active_at(sp, x) == False{} : Bool}),
            bsearch_diff_pos(diff, fp, lo, hi, {==}, nat_lt_of_le_neq(lo, hi, hle1, heq), hle2, hspan),
            _ => h_1mid_le_hi => h_rspan =>
              quad_elim(
                {Nat.is_le(1n+mid, M.bsearch_go(fp, sp, 1n+mid, hi)) == True{} : Bool},
                {Nat.is_le(M.bsearch_go(fp, sp, 1n+mid, hi), hi) == True{} : Bool},
                {M.spork_active_at(sp, M.bsearch_go(fp, sp, 1n+mid, hi)) == True{} : Bool},
                (@+x: Nat -> {Nat.is_le(1n+mid, x) == True{} : Bool} -> {Nat.is_lt(x, M.bsearch_go(fp, sp, 1n+mid, hi)) == True{} : Bool} -> {M.spork_active_at(sp, x) == False{} : Bool}),
                {Nat.is_le(lo, M.bsearch_go(fp, sp, 1n+mid, hi)) == True{} : Bool}
                & {Nat.is_le(M.bsearch_go(fp, sp, 1n+mid, hi), hi) == True{} : Bool}
                & {M.spork_active_at(sp, M.bsearch_go(fp, sp, 1n+mid, hi)) == True{} : Bool}
                & (@+x: Nat -> {Nat.is_le(lo, x) == True{} : Bool} -> {Nat.is_lt(x, M.bsearch_go(fp, sp, 1n+mid, hi)) == True{} : Bool} -> {M.spork_active_at(sp, x) == False{} : Bool}),
                ih(1n+mid, hi, h_1mid_le_hi, h_rspan, hact),
                ih_lo => ih_hi => ih_act => ih_min =>
                  h_lo_le_1mid = Arith.nat_le_trans(lo, mid, 1n+mid, Arith.nat_le_add_r(lo, half), Arith.nat_lt_implies_le(mid, 1n+mid, Arith.nat_lt_succ_self(mid)))
                  (Arith.nat_le_trans(lo, 1n+mid, M.bsearch_go(fp, sp, 1n+mid, hi), h_lo_le_1mid, ih_lo),
                    (ih_hi,
                     (ih_act,
                      x => _ => hx_lt => bsearch_right_min(Nat.is_le(1n+mid, x), sp, lo, mid, M.bsearch_go(fp, sp, 1n+mid, hi), x, {==}, hma, hx_lt, ih_min(x))))))))

law bsearch_go_inv:
  for +fuel: Nat
  for +sp: M.SporkSchedule
  for +lo: Nat
  for +hi: Nat
  for hle: {Nat.is_le(lo, hi) == True{} : Bool}
  for hspan: {Nat.is_le(Nat.sub(hi, lo), fuel) == True{} : Bool}
  for hact: {M.spork_active_at(sp, hi) == True{} : Bool}
  {Nat.is_le(lo, M.bsearch_go(fuel, sp, lo, hi)) == True{} : Bool}
  & {Nat.is_le(M.bsearch_go(fuel, sp, lo, hi), hi) == True{} : Bool}
  & {M.spork_active_at(sp, M.bsearch_go(fuel, sp, lo, hi)) == True{} : Bool}
  & (@+x: Nat -> {Nat.is_le(lo, x) == True{} : Bool} ->
     {Nat.is_lt(x, M.bsearch_go(fuel, sp, lo, hi)) == True{} : Bool} ->
     {M.spork_active_at(sp, x) == False{} : Bool})

def bsearch_go_inv(fuel, sp, lo, hi, hle, hspan, hact):
  match fuel:
    case 0n:
      dup_k(Bool, Nat.is_le(lo, hi), True{},
        {Nat.is_le(lo, lo) == True{} : Bool}
        & {Nat.is_le(lo, hi) == True{} : Bool}
        & {M.spork_active_at(sp, lo) == True{} : Bool}
        & (@+x: Nat -> {Nat.is_le(lo, x) == True{} : Bool} -> {Nat.is_lt(x, lo) == True{} : Bool} -> {M.spork_active_at(sp, x) == False{} : Bool}),
        hle)(hle1 => hle2 =>
          e_sub0 = nat_le_zero_to_eq(Nat.sub(hi, lo), hspan)
          e_hi_lo = Equal.trans(Nat, hi, Nat.add(lo, 0n), lo,
            Equal.trans(Nat, hi, Nat.add(lo, Nat.sub(hi, lo)), Nat.add(lo, 0n),
              Equal.sym(Nat, Nat.add(lo, Nat.sub(hi, lo)), hi, Arith.nat_le_add_sub(hi, lo, hle1)),
              cong(Nat, Nat, Nat.sub(hi, lo), 0n, v => Nat.add(lo, v), e_sub0)),
            Arith.add_zero_r(lo))
          (Arith.nat_le_refl(lo),
            (hle2,
             (Equal.trans(Bool, M.spork_active_at(sp, lo), M.spork_active_at(sp, hi), True{},
                cong(Nat, Bool, lo, hi, v => M.spork_active_at(sp, v), Equal.sym(Nat, hi, lo, e_hi_lo)), hact),
              x => hge => hlt => Arith.absurd({M.spork_active_at(sp, x) == False{} : Bool}, Arith.nat_lt_not_le(x, lo, hlt, hge))))))
    case 1n+fp:
      bsearch_go_inv_step(
        Nat.is_eq(lo, hi),
        M.spork_active_at(sp, Nat.add(lo, Nat.div(Nat.sub(hi, lo), 2n))),
        fp, sp, lo, hi, {==}, {==}, hle, hspan, hact,
        lo2 => hi2 => hl2 => hs2 => ha2 => bsearch_go_inv(fp, sp, lo2, hi2, hl2, hs2, ha2))

# Law 17: recovery_bsearch_finds_exact_earliest_active_height
law recovery_bsearch_some:
  for +sp: M.SporkSchedule
  for +lo: Nat
  for +hi: Nat
  for hle: {Nat.is_le(lo, hi) == True{} : Bool}
  for hact: {M.spork_active_at(sp, hi) == True{} : Bool}
  {M.recovery_height_bsearch(sp, lo, hi) == Some{M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi)} : Maybe<&2, Nat>}

def recovery_bsearch_some(sp, lo, hi, hle, hact):
  hv = Arith.bool_and_intro(Nat.is_le(lo, hi), M.spork_active_at(sp, hi), hle, hact)
  %sym_t(Bool.and(Nat.is_le(lo, hi), M.spork_active_at(sp, hi)), hv) :
    {M.recovery_bsearch_dispatch(_, sp, lo, hi) == Some{M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi)} : Maybe<&2, Nat>}
  {==}

law recovery_bsearch_earliest_exact:
  for +sp: M.SporkSchedule
  for +lo: Nat
  for +hi: Nat
  for +x: Nat
  for hle: {Nat.is_le(lo, hi) == True{} : Bool}
  for hact: {M.spork_active_at(sp, hi) == True{} : Bool}
  {M.recovery_height_bsearch(sp, lo, hi) == Some{M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi)} : Maybe<&2, Nat>}
  & {Nat.is_le(lo, M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi)) == True{} : Bool}
  & {Nat.is_le(M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi), hi) == True{} : Bool}
  & {M.spork_active_at(sp, M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi)) == True{} : Bool}
  & ({Nat.is_le(lo, x) == True{} : Bool} ->
     {Nat.is_lt(x, M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi)) == True{} : Bool} ->
     {M.spork_active_at(sp, x) == False{} : Bool})

def recovery_bsearch_earliest_exact(sp, lo, hi, x, hle, hact):
  dup_k(Bool, Nat.is_le(lo, hi), True{},
    {M.recovery_height_bsearch(sp, lo, hi) == Some{M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi)} : Maybe<&2, Nat>}
    & {Nat.is_le(lo, M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi)) == True{} : Bool}
    & {Nat.is_le(M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi), hi) == True{} : Bool}
    & {M.spork_active_at(sp, M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi)) == True{} : Bool}
    & ({Nat.is_le(lo, x) == True{} : Bool} ->
       {Nat.is_lt(x, M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi)) == True{} : Bool} ->
       {M.spork_active_at(sp, x) == False{} : Bool}),
    hle)(hl1 => hl2 =>
      dup_k(Bool, M.spork_active_at(sp, hi), True{},
        {M.recovery_height_bsearch(sp, lo, hi) == Some{M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi)} : Maybe<&2, Nat>}
        & {Nat.is_le(lo, M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi)) == True{} : Bool}
        & {Nat.is_le(M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi), hi) == True{} : Bool}
        & {M.spork_active_at(sp, M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi)) == True{} : Bool}
        & ({Nat.is_le(lo, x) == True{} : Bool} ->
           {Nat.is_lt(x, M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi)) == True{} : Bool} ->
           {M.spork_active_at(sp, x) == False{} : Bool}),
        hact)(ha1 => ha2 =>
          quad_elim(
            {Nat.is_le(lo, M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi)) == True{} : Bool},
            {Nat.is_le(M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi), hi) == True{} : Bool},
            {M.spork_active_at(sp, M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi)) == True{} : Bool},
            (@+y: Nat -> {Nat.is_le(lo, y) == True{} : Bool} -> {Nat.is_lt(y, M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi)) == True{} : Bool} -> {M.spork_active_at(sp, y) == False{} : Bool}),
            {M.recovery_height_bsearch(sp, lo, hi) == Some{M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi)} : Maybe<&2, Nat>}
            & {Nat.is_le(lo, M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi)) == True{} : Bool}
            & {Nat.is_le(M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi), hi) == True{} : Bool}
            & {M.spork_active_at(sp, M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi)) == True{} : Bool}
            & ({Nat.is_le(lo, x) == True{} : Bool} ->
               {Nat.is_lt(x, M.bsearch_go(Nat.sub(hi, lo), sp, lo, hi)) == True{} : Bool} ->
               {M.spork_active_at(sp, x) == False{} : Bool}),
            bsearch_go_inv(Nat.sub(hi, lo), sp, lo, hi, hl2, Arith.nat_le_refl(Nat.sub(hi, lo)), ha2),
            p_lo => p_hi => p_act => p_min =>
              (recovery_bsearch_some(sp, lo, hi, hl1, ha1),
                (p_lo, (p_hi, (p_act, p_min(x))))))))

law spork_inactive_h1:
  for sp: M.SporkSchedule
  {M.spork_active_at(sp, 1n) == False{} : Bool}

def spork_inactive_h1(sp):
  match sp:
    case M.SporkSched{False{}, _}:
      {==}
    case M.SporkSched{True{}, _}:
      {==}

law recovery_bsearch_empty:
  for +sp: M.SporkSchedule
  for +lo: Nat
  for +hi: Nat
  for hlt: {Nat.is_lt(hi, lo) == True{} : Bool}
  {M.recovery_height_bsearch(sp, lo, hi) == None{} : Maybe<&2, Nat>}

def recovery_bsearch_empty(sp, lo, hi, hlt):
  hf = bool_and_false_l(Nat.is_le(lo, hi), M.spork_active_at(sp, hi), Arith.nat_le_false_of_lt(hi, lo, hlt))
  %sym_f(Bool.and(Nat.is_le(lo, hi), M.spork_active_at(sp, hi)), hf) :
    {M.recovery_bsearch_dispatch(_, sp, lo, hi) == None{} : Maybe<&2, Nat>}
  {==}

law recovery_bsearch_inactive:
  for +sp: M.SporkSchedule
  for +lo: Nat
  for +hi: Nat
  for hin: {M.spork_active_at(sp, hi) == False{} : Bool}
  {M.recovery_height_bsearch(sp, lo, hi) == None{} : Maybe<&2, Nat>}

def recovery_bsearch_inactive(sp, lo, hi, hin):
  hf = bool_and_false_r(Nat.is_le(lo, hi), M.spork_active_at(sp, hi), hin)
  %sym_f(Bool.and(Nat.is_le(lo, hi), M.spork_active_at(sp, hi)), hf) :
    {M.recovery_bsearch_dispatch(_, sp, lo, hi) == None{} : Maybe<&2, Nat>}
  {==}

# Law 12: recovery_bsearch_spec
def Laws.recovery_bsearch_spec(sp, lo, hi, x):
  (spork_inactive_h1(sp),
    ((hlt => recovery_bsearch_empty(sp, lo, hi, hlt)),
     ((hin => recovery_bsearch_inactive(sp, lo, hi, hin)),
      (hle => hact => recovery_bsearch_earliest_exact(sp, lo, hi, x, hle, hact)))))

# Law 19: token_burn_recovery_ma_accepts_only_earliest_for_pre_spork_embedded_burn
law ma_valid_exact:
  for +sp: M.SporkSchedule
  for is_emb: Bool
  for is_burn: Bool
  for +sc: Nat
  for fh: Nat
  {M.contract_receive_ma_valid(sp, is_emb, is_burn, sc, fh, sc) == True{} : Bool}

def ma_valid_exact(sp, is_emb, is_burn, sc, fh):
  %sym_t(Nat.is_eq(sc, sc), Arith.nat_eq_refl(sc)) :
    {M.contract_receive_ma_dispatch(_, sp, is_emb, is_burn, sc, fh, sc) == True{} : Bool}
  {==}

law ma_valid_not_burn:
  for +sp: M.SporkSchedule
  for +is_emb: Bool
  for +is_burn: Bool
  for +sc: Nat
  for +fh: Nat
  for +ma: Nat
  for hne: {Nat.is_eq(ma, sc) == False{} : Bool}
  for hnb: {is_burn == False{} : Bool}
  {M.contract_receive_ma_valid(sp, is_emb, is_burn, sc, fh, ma) == False{} : Bool}

def ma_valid_not_burn(sp, is_emb, is_burn, sc, fh, ma, hne, hnb):
  %sym_f(Nat.is_eq(ma, sc), hne) :
    {M.contract_receive_ma_dispatch(_, sp, is_emb, is_burn, sc, fh, ma) == False{} : Bool}
  hf1 = bool_and_false_l(is_burn, Bool.not(M.spork_active_at(sp, sc)), hnb)
  hf2 = bool_and_false_r(is_emb, Bool.and(is_burn, Bool.not(M.spork_active_at(sp, sc))), hf1)
  %sym_f(Bool.and(is_emb, Bool.and(is_burn, Bool.not(M.spork_active_at(sp, sc)))), hf2) :
    {M.contract_receive_ma_recovery(_, sp, sc, fh, ma) == False{} : Bool}
  {==}

law ma_valid_not_emb:
  for +sp: M.SporkSchedule
  for +is_emb: Bool
  for +is_burn: Bool
  for +sc: Nat
  for +fh: Nat
  for +ma: Nat
  for hne: {Nat.is_eq(ma, sc) == False{} : Bool}
  for hne_emb: {is_emb == False{} : Bool}
  {M.contract_receive_ma_valid(sp, is_emb, is_burn, sc, fh, ma) == False{} : Bool}

def ma_valid_not_emb(sp, is_emb, is_burn, sc, fh, ma, hne, hne_emb):
  %sym_f(Nat.is_eq(ma, sc), hne) :
    {M.contract_receive_ma_dispatch(_, sp, is_emb, is_burn, sc, fh, ma) == False{} : Bool}
  hf = bool_and_false_l(is_emb, Bool.and(is_burn, Bool.not(M.spork_active_at(sp, sc))), hne_emb)
  %sym_f(Bool.and(is_emb, Bool.and(is_burn, Bool.not(M.spork_active_at(sp, sc)))), hf) :
    {M.contract_receive_ma_recovery(_, sp, sc, fh, ma) == False{} : Bool}
  {==}

law ma_valid_already_post_spork:
  for +sp: M.SporkSchedule
  for +is_emb: Bool
  for +is_burn: Bool
  for +sc: Nat
  for +fh: Nat
  for +ma: Nat
  for hne: {Nat.is_eq(ma, sc) == False{} : Bool}
  for hact: {M.spork_active_at(sp, sc) == True{} : Bool}
  {M.contract_receive_ma_valid(sp, is_emb, is_burn, sc, fh, ma) == False{} : Bool}

def ma_valid_already_post_spork(sp, is_emb, is_burn, sc, fh, ma, hne, hact):
  %sym_f(Nat.is_eq(ma, sc), hne) :
    {M.contract_receive_ma_dispatch(_, sp, is_emb, is_burn, sc, fh, ma) == False{} : Bool}
  h_not_pre = cong(Bool, Bool, M.spork_active_at(sp, sc), True{}, Bool.not, hact)
  hf1 = bool_and_false_r(is_burn, Bool.not(M.spork_active_at(sp, sc)), h_not_pre)
  hf2 = bool_and_false_r(is_emb, Bool.and(is_burn, Bool.not(M.spork_active_at(sp, sc))), hf1)
  %sym_f(Bool.and(is_emb, Bool.and(is_burn, Bool.not(M.spork_active_at(sp, sc)))), hf2) :
    {M.contract_receive_ma_recovery(_, sp, sc, fh, ma) == False{} : Bool}
  {==}

law ma_valid_recovery_step:
  for eq: Bool
  for +sp: M.SporkSchedule
  for +sc: Nat
  for +fh: Nat
  for hpre: {M.spork_active_at(sp, sc) == False{} : Bool}
  for hle: {Nat.is_le(sc, fh) == True{} : Bool}
  for hact: {M.spork_active_at(sp, fh) == True{} : Bool}
  {M.contract_receive_ma_dispatch(eq, sp, True{}, True{}, sc, fh, M.bsearch_go(Nat.sub(fh, sc), sp, sc, fh)) == True{} : Bool}

def ma_valid_recovery_step(eq, sp, sc, fh, hpre, hle, hact):
  match eq:
    case True{}:
      {==}
    case False{}:
      %sym_f(M.spork_active_at(sp, sc), hpre) :
        {M.contract_receive_ma_recovery(Bool.not(_), sp, sc, fh, M.bsearch_go(Nat.sub(fh, sc), sp, sc, fh)) == True{} : Bool}
      e_bs = recovery_bsearch_some(sp, sc, fh, hle, hact)
      Equal.trans(Bool,
        M.maybe_nat_eq(M.recovery_height_bsearch(sp, sc, fh), Some{M.bsearch_go(Nat.sub(fh, sc), sp, sc, fh)}),
        Nat.is_eq(M.bsearch_go(Nat.sub(fh, sc), sp, sc, fh), M.bsearch_go(Nat.sub(fh, sc), sp, sc, fh)),
        True{},
        cong(Maybe<&2, Nat>, Bool,
          M.recovery_height_bsearch(sp, sc, fh), Some{M.bsearch_go(Nat.sub(fh, sc), sp, sc, fh)},
          m => M.maybe_nat_eq(m, Some{M.bsearch_go(Nat.sub(fh, sc), sp, sc, fh)}), e_bs),
        Arith.nat_eq_refl(M.bsearch_go(Nat.sub(fh, sc), sp, sc, fh)))

def Laws.token_burn_recovery_ma_accepts_only_earliest_for_pre_spork_embedded_burn(sp, is_emb_sender, is_token_burn, send_conf_h, frontier_h, ma_h):
  (ma_valid_exact(sp, is_emb_sender, is_token_burn, send_conf_h, frontier_h),
    (hne => hnb => ma_valid_not_burn(sp, is_emb_sender, is_token_burn, send_conf_h, frontier_h, ma_h, hne, hnb),
     (hne => hne_emb => ma_valid_not_emb(sp, is_emb_sender, is_token_burn, send_conf_h, frontier_h, ma_h, hne, hne_emb),
      (hne => hact => ma_valid_already_post_spork(sp, is_emb_sender, is_token_burn, send_conf_h, frontier_h, ma_h, hne, hact),
       hpre => hle => hact => ma_valid_recovery_step(
         Nat.is_eq(M.bsearch_go(Nat.sub(frontier_h, send_conf_h), sp, send_conf_h, frontier_h), send_conf_h),
         sp, send_conf_h, frontier_h, hpre, hle, hact)))))

# =============================================================================
# Section 4: Height Monotonicity & End-to-End Story (Law 20)
# =============================================================================

law accts_debit_height_mono_step:
  for hit: Bool
  for +ea: Nat
  for +eb: Nat
  for +eh: Nat
  for +amt: Nat
  for +rest: List<&2, M.Acct>
  for +from: Nat
  for +a: Nat
  for hhit: {Nat.is_eq(ea, from) == hit : Bool}
  for ih: {Nat.is_le(M.accts_get_height(rest, a), M.accts_get_height(M.accts_debit_go(rest, from, amt, True{}), a)) == True{} : Bool}
  {Nat.is_le(M.accts_get_height(M.AcctRec{ea, eb, eh} <> rest, a),
     M.accts_get_height(M.accts_debit_step(hit, ea, eb, eh, amt, True{}, rest, M.accts_debit_go(rest, from, amt, True{})), a)) == True{} : Bool}

def accts_debit_height_mono_pick(
  same: Bool,
  +eh: Nat,
  +h_rest: Nat
) -> {Nat.is_le(M.pick_nat(same, eh, h_rest), M.pick_nat(same, 1n+eh, h_rest)) == True{} : Bool}:
  match same:
    case True{}:
      Arith.nat_lt_implies_le(eh, 1n+eh, Arith.nat_lt_succ_self(eh))
    case False{}:
      Arith.nat_le_refl(h_rest)

def accts_debit_height_mono_miss(
  same: Bool,
  +eh: Nat,
  +h1: Nat,
  +h2: Nat,
  ih: {Nat.is_le(h1, h2) == True{} : Bool}
) -> {Nat.is_le(M.pick_nat(same, eh, h1), M.pick_nat(same, eh, h2)) == True{} : Bool}:
  match same:
    case True{}:
      Arith.nat_le_refl(eh)
    case False{}:
      ih

def accts_debit_height_mono_step(hit, ea, eb, eh, amt, rest, from, a, hhit, ih):
  match hit:
    case True{}:
      accts_debit_height_mono_pick(Nat.is_eq(ea, a), eh, M.accts_get_height(rest, a))
    case False{}:
      accts_debit_height_mono_miss(Nat.is_eq(ea, a), eh, M.accts_get_height(rest, a), M.accts_get_height(M.accts_debit_go(rest, from, amt, True{}), a), ih)

law accts_debit_height_mono:
  for xs: List<&2, M.Acct>
  for +from: Nat
  for +amt: Nat
  for +a: Nat
  {Nat.is_le(M.accts_get_height(xs, a), M.accts_get_height(M.accts_debit_go(xs, from, amt, True{}), a)) == True{} : Bool}

def accts_debit_height_mono(xs, from, amt, a):
  match xs:
    case Nil{}:
      Arith.nat_le_zero(M.pick_nat(Nat.is_eq(from, a), 1n, 0n))
    case M.AcctRec{+ea, +eb, +eh} <> +rest:
      accts_debit_height_mono_step(Nat.is_eq(ea, from), ea, eb, eh, amt, rest, from, a, {==},
        accts_debit_height_mono(rest, from, amt, a))

law accts_credit_height_mono_step:
  for hit: Bool
  for +ea: Nat
  for +eb: Nat
  for +eh: Nat
  for +amt: Nat
  for +rest: List<&2, M.Acct>
  for +recv: Nat
  for +a: Nat
  for ih: {Nat.is_le(M.accts_get_height(rest, a), M.accts_get_height(M.accts_credit_go(rest, recv, amt, True{}), a)) == True{} : Bool}
  {Nat.is_le(M.accts_get_height(M.AcctRec{ea, eb, eh} <> rest, a),
     M.accts_get_height(M.accts_credit_step(hit, ea, eb, eh, amt, True{}, rest, M.accts_credit_go(rest, recv, amt, True{})), a)) == True{} : Bool}

def accts_credit_height_mono_step(hit, ea, eb, eh, amt, rest, recv, a, ih):
  match hit:
    case True{}:
      accts_debit_height_mono_pick(Nat.is_eq(ea, a), eh, M.accts_get_height(rest, a))
    case False{}:
      accts_debit_height_mono_miss(Nat.is_eq(ea, a), eh, M.accts_get_height(rest, a), M.accts_get_height(M.accts_credit_go(rest, recv, amt, True{}), a), ih)

law accts_credit_height_mono:
  for xs: List<&2, M.Acct>
  for +recv: Nat
  for +amt: Nat
  for +a: Nat
  {Nat.is_le(M.accts_get_height(xs, a), M.accts_get_height(M.accts_credit_go(xs, recv, amt, True{}), a)) == True{} : Bool}

def accts_credit_height_mono(xs, recv, amt, a):
  match xs:
    case Nil{}:
      Arith.nat_le_zero(M.pick_nat(Nat.is_eq(recv, a), 1n, 0n))
    case M.AcctRec{+ea, +eb, +eh} <> +rest:
      accts_credit_height_mono_step(Nat.is_eq(ea, recv), ea, eb, eh, amt, rest, recv, a,
        accts_credit_height_mono(rest, recv, amt, a))

law send_height_mono_bal:
  for bal_ok: Bool
  for +accts: List<&2, M.Acct>
  for sends: List<&2, M.SendRec>
  for nid: Nat
  for +from: Nat
  for to: Nat
  for +amt: Nat
  for +a: Nat
  {Nat.is_le(M.accts_get_height(accts, a), M.acct_height(M.lsr_ledger(M.ledger_send_bal(bal_ok, accts, sends, nid, from, to, amt)), a)) == True{} : Bool}

def send_height_mono_bal(bal_ok, accts, sends, nid, from, to, amt, a):
  match bal_ok:
    case False{}:
      Arith.nat_le_refl(M.accts_get_height(accts, a))
    case True{}:
      accts_debit_height_mono(accts, from, amt, a)

law send_height_mono_ht:
  for ht_ok: Bool
  for +accts: List<&2, M.Acct>
  for sends: List<&2, M.SendRec>
  for nid: Nat
  for +from: Nat
  for to: Nat
  for +amt: Nat
  for +a: Nat
  {Nat.is_le(M.accts_get_height(accts, a), M.acct_height(M.lsr_ledger(M.ledger_send_ht(ht_ok, accts, sends, nid, from, to, amt)), a)) == True{} : Bool}

def send_height_mono_ht(ht_ok, accts, sends, nid, from, to, amt, a):
  match ht_ok:
    case False{}:
      Arith.nat_le_refl(M.accts_get_height(accts, a))
    case True{}:
      send_height_mono_bal(M.send_balance_ok(M.accts_get_bal(accts, from), amt), accts, sends, nid, from, to, amt, a)

law recv_height_mono_already:
  for already: Bool
  for +accts: List<&2, M.Acct>
  for sends: List<&2, M.SendRec>
  for nid: Nat
  for +recv: Nat
  for sid: Nat
  for +amt: Nat
  for +a: Nat
  {Nat.is_le(M.accts_get_height(accts, a), M.acct_height(M.lsr_ledger(M.ledger_recv_already(already, accts, sends, nid, recv, sid, amt)), a)) == True{} : Bool}

def recv_height_mono_already(already, accts, sends, nid, recv, sid, amt, a):
  match already:
    case True{}:
      Arith.nat_le_refl(M.accts_get_height(accts, a))
    case False{}:
      accts_credit_height_mono(accts, recv, amt, a)

law recv_height_mono_addr:
  for addr_ok: Bool
  for +accts: List<&2, M.Acct>
  for sends: List<&2, M.SendRec>
  for nid: Nat
  for +recv: Nat
  for sid: Nat
  for +amt: Nat
  for rcvd: Bool
  for +a: Nat
  {Nat.is_le(M.accts_get_height(accts, a), M.acct_height(M.lsr_ledger(M.ledger_recv_addr(addr_ok, accts, sends, nid, recv, sid, amt, rcvd)), a)) == True{} : Bool}

def recv_height_mono_addr(addr_ok, accts, sends, nid, recv, sid, amt, rcvd, a):
  match addr_ok:
    case False{}:
      Arith.nat_le_refl(M.accts_get_height(accts, a))
    case True{}:
      recv_height_mono_already(rcvd, accts, sends, nid, recv, sid, amt, a)

law recv_height_mono_conf:
  for conf_ok: Bool
  for +accts: List<&2, M.Acct>
  for sends: List<&2, M.SendRec>
  for nid: Nat
  for +recv: Nat
  for sid: Nat
  for to: Nat
  for +amt: Nat
  for rcvd: Bool
  for strict: Bool
  for +a: Nat
  {Nat.is_le(M.accts_get_height(accts, a), M.acct_height(M.lsr_ledger(M.ledger_recv_conf(conf_ok, accts, sends, nid, recv, sid, to, amt, rcvd, strict)), a)) == True{} : Bool}

def recv_height_mono_conf(conf_ok, accts, sends, nid, recv, sid, to, amt, rcvd, strict, a):
  match conf_ok:
    case False{}:
      Arith.nat_le_refl(M.accts_get_height(accts, a))
    case True{}:
      recv_height_mono_addr(M.recv_addressee_ok(strict, recv, to), accts, sends, nid, recv, sid, amt, rcvd, a)

law recv_height_mono_found:
  for ms: Maybe<&2, M.SendRec>
  for +accts: List<&2, M.Acct>
  for sends: List<&2, M.SendRec>
  for nid: Nat
  for +recv: Nat
  for sid: Nat
  for strict: Bool
  for +a: Nat
  {Nat.is_le(M.accts_get_height(accts, a), M.acct_height(M.lsr_ledger(M.ledger_recv_found(ms, accts, sends, nid, recv, sid, strict)), a)) == True{} : Bool}

def recv_height_mono_found(ms, accts, sends, nid, recv, sid, strict, a):
  match ms:
    case None{}:
      Arith.nat_le_refl(M.accts_get_height(accts, a))
    case Some{M.SRec{_, _, to, amt, conf, rcvd}}:
      recv_height_mono_conf(M.recv_check_confirmed(conf), accts, sends, nid, recv, sid, to, amt, rcvd, strict, a)

law recv_height_mono_ht:
  for ht_ok: Bool
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for nid: Nat
  for +recv: Nat
  for +sid: Nat
  for strict: Bool
  for +a: Nat
  {Nat.is_le(M.accts_get_height(accts, a), M.acct_height(M.lsr_ledger(M.ledger_recv_ht(ht_ok, accts, sends, nid, recv, sid, strict)), a)) == True{} : Bool}

def recv_height_mono_ht(ht_ok, accts, sends, nid, recv, sid, strict, a):
  match ht_ok:
    case False{}:
      Arith.nat_le_refl(M.accts_get_height(accts, a))
    case True{}:
      recv_height_mono_found(M.sends_find(sends, sid), accts, sends, nid, recv, sid, strict, a)

law accts_advance_refund_height_mono:
  for +accts: List<&2, M.Acct>
  for +recv: Nat
  for +a: Nat
  {Nat.is_le(M.accts_get_height(accts, a),
     M.accts_get_height(M.accts_advance_refund_height(accts, recv), a)) == True{} : Bool}

def accts_advance_refund_height_mono(accts, recv, a):
  Arith.nat_le_trans(
    M.accts_get_height(accts, a),
    M.accts_get_height(M.accts_credit_go(accts, recv, 0n, True{}), a),
    M.accts_get_height(M.accts_credit_go(M.accts_credit_go(accts, recv, 0n, True{}), recv, 0n, True{}), a),
    accts_credit_height_mono(accts, recv, 0n, a),
    accts_credit_height_mono(M.accts_credit_go(accts, recv, 0n, True{}), recv, 0n, a))

law accts_advance_refund_height_same:
  for +accts: List<&2, M.Acct>
  for +recv: Nat
  {M.accts_get_height(M.accts_advance_refund_height(accts, recv), recv) ==
   2n+M.accts_get_height(accts, recv) : Nat}

def accts_advance_refund_height_same(accts, recv):
  e1 = accts_credit_get_height_same(accts, recv, 0n)
  e2 = accts_credit_get_height_same(M.accts_credit_go(accts, recv, 0n, True{}), recv, 0n)
  Equal.trans(Nat,
    M.accts_get_height(M.accts_credit_go(M.accts_credit_go(accts, recv, 0n, True{}), recv, 0n, True{}), recv),
    1n+M.accts_get_height(M.accts_credit_go(accts, recv, 0n, True{}), recv),
    2n+M.accts_get_height(accts, recv),
    e2,
    cong(Nat, Nat,
      M.accts_get_height(M.accts_credit_go(accts, recv, 0n, True{}), recv),
      1n+M.accts_get_height(accts, recv),
      x => 1n+x, e1))

law emb_outcome_height_mono:
  for out: M.EmbOutcome
  for +accts: List<&2, M.Acct>
  for sends: List<&2, M.SendRec>
  for nid: Nat
  for +recv: Nat
  for fr: Nat
  for sid: Nat
  for +a: Nat
  {Nat.is_le(M.accts_get_height(accts, a),
     M.acct_height(M.ledger_emb_apply_outcome(out, accts, sends, nid, recv, fr, sid), a)) == True{} : Bool}

def emb_outcome_height_mono(out, accts, sends, nid, recv, fr, sid, a):
  match out:
    case M.EmbDeposited{amt}:
      accts_credit_height_mono(accts, recv, amt, a)
    case M.EmbMethodOk{amt}:
      accts_credit_height_mono(accts, recv, amt, a)
    case M.EmbRefundUser{_}:
      accts_advance_refund_height_mono(accts, recv, a)
    case M.EmbRefundContract{_}:
      accts_advance_refund_height_mono(accts, recv, a)
    case M.EmbRollbackNoRefund{}:
      accts_credit_height_mono(accts, recv, 0n, a)
    case M.EmbStalled{}:
      Arith.nat_le_refl(M.accts_get_height(accts, a))

law emb_apply_ht_height_mono:
  for ht_ok: Bool
  for out: M.EmbOutcome
  for +accts: List<&2, M.Acct>
  for sends: List<&2, M.SendRec>
  for nid: Nat
  for +recv: Nat
  for fr: Nat
  for sid: Nat
  for +a: Nat
  {Nat.is_le(M.accts_get_height(accts, a),
     M.acct_height(M.ledger_emb_apply_ht(ht_ok, out, accts, sends, nid, recv, fr, sid), a)) == True{} : Bool}

def emb_apply_ht_height_mono(ht_ok, out, accts, sends, nid, recv, fr, sid, a):
  match ht_ok:
    case False{}:
      Arith.nat_le_refl(M.accts_get_height(accts, a))
    case True{}:
      emb_outcome_height_mono(out, accts, sends, nid, recv, fr, sid, a)

law emb_recv_height_mono_already:
  for already: Bool
  for +accts: List<&2, M.Acct>
  for sends: List<&2, M.SendRec>
  for nid: Nat
  for +recv: Nat
  for fr: Nat
  for sid: Nat
  for h: Nat
  for amt: Nat
  for rsp: Bool
  for semb: Bool
  for demp: Bool
  for mok: Bool
  for +a: Nat
  {Nat.is_le(M.accts_get_height(accts, a),
     M.acct_height(M.ledger_emb_recv_already(already, accts, sends, nid, recv, fr, sid, h, amt, rsp, semb, demp, mok), a)) == True{} : Bool}

def emb_recv_height_mono_already(already, accts, sends, nid, recv, fr, sid, h, amt, rsp, semb, demp, mok, a):
  match already:
    case True{}:
      Arith.nat_le_refl(M.accts_get_height(accts, a))
    case False{}:
      +out = M.embedded_receive_outcome(rsp, semb, demp, mok, amt)
      emb_apply_ht_height_mono(
        M.emb_parent_height_ok(h, M.accts_get_height(accts, recv), M.emb_outcome_height_delta(out)),
        out, accts, sends, nid, recv, fr, sid, a)

law emb_recv_height_mono_addr:
  for addr_ok: Bool
  for +accts: List<&2, M.Acct>
  for sends: List<&2, M.SendRec>
  for nid: Nat
  for +recv: Nat
  for fr: Nat
  for sid: Nat
  for h: Nat
  for amt: Nat
  for rcvd: Bool
  for rsp: Bool
  for semb: Bool
  for demp: Bool
  for mok: Bool
  for +a: Nat
  {Nat.is_le(M.accts_get_height(accts, a),
     M.acct_height(M.ledger_emb_recv_addr(addr_ok, accts, sends, nid, recv, fr, sid, h, amt, rcvd, rsp, semb, demp, mok), a)) == True{} : Bool}

def emb_recv_height_mono_addr(addr_ok, accts, sends, nid, recv, fr, sid, h, amt, rcvd, rsp, semb, demp, mok, a):
  match addr_ok:
    case False{}:
      Arith.nat_le_refl(M.accts_get_height(accts, a))
    case True{}:
      emb_recv_height_mono_already(rcvd, accts, sends, nid, recv, fr, sid, h, amt, rsp, semb, demp, mok, a)

law emb_recv_height_mono_conf:
  for conf_ok: Bool
  for +accts: List<&2, M.Acct>
  for sends: List<&2, M.SendRec>
  for nid: Nat
  for +recv: Nat
  for fr: Nat
  for sid: Nat
  for h: Nat
  for to: Nat
  for amt: Nat
  for rcvd: Bool
  for strict: Bool
  for rsp: Bool
  for semb: Bool
  for demp: Bool
  for mok: Bool
  for +a: Nat
  {Nat.is_le(M.accts_get_height(accts, a),
     M.acct_height(M.ledger_emb_recv_conf(conf_ok, accts, sends, nid, recv, fr, sid, h, to, amt, rcvd, strict, rsp, semb, demp, mok), a)) == True{} : Bool}

def emb_recv_height_mono_conf(conf_ok, accts, sends, nid, recv, fr, sid, h, to, amt, rcvd, strict, rsp, semb, demp, mok, a):
  match conf_ok:
    case False{}:
      Arith.nat_le_refl(M.accts_get_height(accts, a))
    case True{}:
      emb_recv_height_mono_addr(M.recv_addressee_ok(strict, recv, to), accts, sends, nid, recv, fr, sid, h, amt, rcvd, rsp, semb, demp, mok, a)

law emb_recv_height_mono_found:
  for ms: Maybe<&2, M.SendRec>
  for +accts: List<&2, M.Acct>
  for sends: List<&2, M.SendRec>
  for nid: Nat
  for +recv: Nat
  for sid: Nat
  for h: Nat
  for strict: Bool
  for rsp: Bool
  for semb: Bool
  for demp: Bool
  for mok: Bool
  for +a: Nat
  {Nat.is_le(M.accts_get_height(accts, a),
     M.acct_height(M.ledger_emb_recv_found(ms, accts, sends, nid, recv, sid, h, strict, rsp, semb, demp, mok), a)) == True{} : Bool}

def emb_recv_height_mono_found(ms, accts, sends, nid, recv, sid, h, strict, rsp, semb, demp, mok, a):
  match ms:
    case None{}:
      Arith.nat_le_refl(M.accts_get_height(accts, a))
    case Some{M.SRec{_, fr, to, amt, conf, rcvd}}:
      emb_recv_height_mono_conf(M.recv_check_confirmed(conf), accts, sends, nid, recv, fr, sid, h, to, amt, rcvd, strict, rsp, semb, demp, mok, a)

law step_height_mono:
  for step: M.LedgerStep
  for l: M.Ledger
  for +a: Nat
  {Nat.is_le(M.acct_height(l, a), M.acct_height(M.apply_step(step, l), a)) == True{} : Bool}

def step_height_mono(step, l, a):
  match step l:
    case M.StepSend{+fr, to, amt, h} M.Led{+accts, sends, nid}:
      send_height_mono_ht(M.send_height_ok(h, M.accts_get_height(accts, fr)), accts, sends, nid, fr, to, amt, a)
    case M.StepConfirm{_} M.Led{accts, _, _}:
      Arith.nat_le_refl(M.accts_get_height(accts, a))
    case M.StepReceive{+recv, sid, h, strict} M.Led{+accts, sends, nid}:
      recv_height_mono_ht(M.recv_height_ok(h, M.accts_get_height(accts, recv)), accts, sends, nid, recv, sid, strict, a)
    case M.StepEmbReceive{recv, +sid, h, strict, rsp, semb, demp, mok} M.Led{accts, +sends, nid}:
      emb_recv_height_mono_found(M.sends_find(sends, sid), accts, sends, nid, recv, sid, h, strict, rsp, semb, demp, mok, a)

law steps_height_mono:
  for steps: List<&2, M.LedgerStep>
  for +l: M.Ledger
  for +a: Nat
  {Nat.is_le(M.acct_height(l, a), M.acct_height(M.apply_steps(steps, l), a)) == True{} : Bool}

def steps_height_mono(steps, l, a):
  match steps:
    case Nil{}:
      Arith.nat_le_refl(M.acct_height(l, a))
    case +st <> +rest:
      Arith.nat_le_trans(
        M.acct_height(l, a),
        M.acct_height(M.apply_step(st, l), a),
        M.acct_height(M.apply_steps(rest, M.apply_step(st, l)), a),
        step_height_mono(st, l, a),
        steps_height_mono(rest, M.apply_step(st, l), a))

law emb_deposit_height_admitted:
  for +l: M.Ledger
  for +sid: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for hfind: {M.find_send(l, sid) == Some{M.SRec{sid, fr, to, amt, True{}, False{}}} : Maybe<&2, M.SendRec>}
  {M.acct_height(M.ledger_emb_receive(l, to, sid, 1n+M.acct_height(l, to), True{}, True{}, True{}, True{}, False{}), to) ==
   1n+M.acct_height(l, to) : Nat}

def emb_deposit_height_admitted(l, sid, fr, to, amt, hfind):
  match l:
    case M.Led{+accts, +sends, nid}:
      %Equal.sym(Maybe<&2, M.SendRec>, M.sends_find(sends, sid), Some{M.SRec{sid, fr, to, amt, True{}, False{}}}, hfind) :
        {M.acct_height(
           M.ledger_emb_recv_found(_, accts, sends, nid, to, sid, 1n+M.accts_get_height(accts, to), True{}, True{}, True{}, True{}, False{}),
           to) == 1n+M.accts_get_height(accts, to) : Nat}
      %sym_t(Nat.is_eq(to, to), Arith.nat_eq_refl(to)) :
        {M.acct_height(
           M.ledger_emb_recv_addr(_, accts, sends, nid, to, fr, sid, 1n+M.accts_get_height(accts, to), amt, False{}, True{}, True{}, True{}, False{}),
           to) == 1n+M.accts_get_height(accts, to) : Nat}
      %sym_t(Nat.is_eq(1n+M.accts_get_height(accts, to), 1n+M.accts_get_height(accts, to)),
             Arith.nat_eq_refl(1n+M.accts_get_height(accts, to))) :
        {M.acct_height(
           M.ledger_emb_apply_ht(_, M.EmbDeposited{amt}, accts, sends, nid, to, fr, sid),
           to) == 1n+M.accts_get_height(accts, to) : Nat}
      accts_credit_get_height_same(accts, to, amt)

law emb_deposit_height_rejected:
  for +l: M.Ledger
  for +sid: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +h: Nat
  for hfind: {M.find_send(l, sid) == Some{M.SRec{sid, fr, to, amt, True{}, False{}}} : Maybe<&2, M.SendRec>}
  for hne: {Nat.is_eq(h, 1n+M.acct_height(l, to)) == False{} : Bool}
  {M.ledger_emb_receive(l, to, sid, h, True{}, True{}, True{}, True{}, False{}) == l : M.Ledger}

def emb_deposit_height_rejected(l, sid, fr, to, amt, h, hfind, hne):
  match l:
    case M.Led{+accts, +sends, nid}:
      %Equal.sym(Maybe<&2, M.SendRec>, M.sends_find(sends, sid), Some{M.SRec{sid, fr, to, amt, True{}, False{}}}, hfind) :
        {M.ledger_emb_recv_found(_, accts, sends, nid, to, sid, h, True{}, True{}, True{}, True{}, False{}) ==
         M.Led{accts, sends, nid} : M.Ledger}
      %sym_t(Nat.is_eq(to, to), Arith.nat_eq_refl(to)) :
        {M.ledger_emb_recv_addr(_, accts, sends, nid, to, fr, sid, h, amt, False{}, True{}, True{}, True{}, False{}) ==
         M.Led{accts, sends, nid} : M.Ledger}
      %sym_f(Nat.is_eq(h, 1n+M.accts_get_height(accts, to)), hne) :
        {M.ledger_emb_apply_ht(_, M.EmbDeposited{amt}, accts, sends, nid, to, fr, sid) ==
         M.Led{accts, sends, nid} : M.Ledger}
      {==}

law emb_user_refund_outcome_eq:
  for rsp: Bool
  for demp: Bool
  for +ap: Nat
  {M.embedded_receive_outcome(rsp, False{}, demp, False{}, 1n+ap) == M.EmbRefundUser{1n+ap} : M.EmbOutcome}

def emb_user_refund_outcome_eq(rsp, demp, ap):
  match rsp demp:
    case True{} True{}:
      {==}
    case True{} False{}:
      {==}
    case False{} True{}:
      {==}
    case False{} False{}:
      {==}

law emb_user_refund_height_admitted:
  for +l: M.Ledger
  for +sid: Nat
  for +fr: Nat
  for +to: Nat
  for +ap: Nat
  for +rsp: Bool
  for +demp: Bool
  for hfind: {M.find_send(l, sid) == Some{M.SRec{sid, fr, to, 1n+ap, True{}, False{}}} : Maybe<&2, M.SendRec>}
  {M.acct_height(M.ledger_emb_receive(l, to, sid, 2n+M.acct_height(l, to), True{}, rsp, False{}, demp, False{}), to) ==
   2n+M.acct_height(l, to) : Nat}

def emb_user_refund_height_admitted(l, sid, fr, to, ap, rsp, demp, hfind):
  match l:
    case M.Led{+accts, +sends, nid}:
      %Equal.sym(Maybe<&2, M.SendRec>, M.sends_find(sends, sid), Some{M.SRec{sid, fr, to, 1n+ap, True{}, False{}}}, hfind) :
        {M.acct_height(
           M.ledger_emb_recv_found(_, accts, sends, nid, to, sid, 2n+M.accts_get_height(accts, to), True{}, rsp, False{}, demp, False{}),
           to) == 2n+M.accts_get_height(accts, to) : Nat}
      %sym_t(Nat.is_eq(to, to), Arith.nat_eq_refl(to)) :
        {M.acct_height(
           M.ledger_emb_recv_addr(_, accts, sends, nid, to, fr, sid, 2n+M.accts_get_height(accts, to), 1n+ap, False{}, rsp, False{}, demp, False{}),
           to) == 2n+M.accts_get_height(accts, to) : Nat}
      %Equal.sym(M.EmbOutcome, M.embedded_receive_outcome(rsp, False{}, demp, False{}, 1n+ap), M.EmbRefundUser{1n+ap},
                 emb_user_refund_outcome_eq(rsp, demp, ap)) :
        {M.acct_height(
           M.ledger_emb_apply_ht(
             M.emb_parent_height_ok(2n+M.accts_get_height(accts, to), M.accts_get_height(accts, to), M.emb_outcome_height_delta(_)),
             _, accts, sends, nid, to, fr, sid),
           to) == 2n+M.accts_get_height(accts, to) : Nat}
      %sym_t(Nat.is_eq(2n+M.accts_get_height(accts, to), 2n+M.accts_get_height(accts, to)),
             Arith.nat_eq_refl(2n+M.accts_get_height(accts, to))) :
        {M.acct_height(
           M.ledger_emb_apply_ht(_, M.EmbRefundUser{1n+ap}, accts, sends, nid, to, fr, sid),
           to) == 2n+M.accts_get_height(accts, to) : Nat}
      accts_advance_refund_height_same(accts, to)

law emb_user_refund_height_rejected:
  for +l: M.Ledger
  for +sid: Nat
  for +fr: Nat
  for +to: Nat
  for +ap: Nat
  for +h: Nat
  for +rsp: Bool
  for +demp: Bool
  for hfind: {M.find_send(l, sid) == Some{M.SRec{sid, fr, to, 1n+ap, True{}, False{}}} : Maybe<&2, M.SendRec>}
  for hne: {Nat.is_eq(h, 2n+M.acct_height(l, to)) == False{} : Bool}
  {M.ledger_emb_receive(l, to, sid, h, True{}, rsp, False{}, demp, False{}) == l : M.Ledger}

def emb_user_refund_height_rejected(l, sid, fr, to, ap, h, rsp, demp, hfind, hne):
  match l:
    case M.Led{+accts, +sends, nid}:
      %Equal.sym(Maybe<&2, M.SendRec>, M.sends_find(sends, sid), Some{M.SRec{sid, fr, to, 1n+ap, True{}, False{}}}, hfind) :
        {M.ledger_emb_recv_found(_, accts, sends, nid, to, sid, h, True{}, rsp, False{}, demp, False{}) ==
         M.Led{accts, sends, nid} : M.Ledger}
      %sym_t(Nat.is_eq(to, to), Arith.nat_eq_refl(to)) :
        {M.ledger_emb_recv_addr(_, accts, sends, nid, to, fr, sid, h, 1n+ap, False{}, rsp, False{}, demp, False{}) ==
         M.Led{accts, sends, nid} : M.Ledger}
      %Equal.sym(M.EmbOutcome, M.embedded_receive_outcome(rsp, False{}, demp, False{}, 1n+ap), M.EmbRefundUser{1n+ap},
                 emb_user_refund_outcome_eq(rsp, demp, ap)) :
        {M.ledger_emb_apply_ht(
           M.emb_parent_height_ok(h, M.accts_get_height(accts, to), M.emb_outcome_height_delta(_)),
           _, accts, sends, nid, to, fr, sid) ==
         M.Led{accts, sends, nid} : M.Ledger}
      %sym_f(Nat.is_eq(h, 2n+M.accts_get_height(accts, to)), hne) :
        {M.ledger_emb_apply_ht(_, M.EmbRefundUser{1n+ap}, accts, sends, nid, to, fr, sid) ==
         M.Led{accts, sends, nid} : M.Ledger}
      {==}

law emb_contract_refund_height_admitted:
  for +l: M.Ledger
  for +sid: Nat
  for +fr: Nat
  for +to: Nat
  for +ap: Nat
  for hfind: {M.find_send(l, sid) == Some{M.SRec{sid, fr, to, 1n+ap, True{}, False{}}} : Maybe<&2, M.SendRec>}
  {M.acct_height(M.ledger_emb_receive(l, to, sid, 2n+M.acct_height(l, to), True{}, True{}, True{}, False{}, False{}), to) ==
   2n+M.acct_height(l, to) : Nat}

def emb_contract_refund_height_admitted(l, sid, fr, to, ap, hfind):
  match l:
    case M.Led{+accts, +sends, nid}:
      %Equal.sym(Maybe<&2, M.SendRec>, M.sends_find(sends, sid), Some{M.SRec{sid, fr, to, 1n+ap, True{}, False{}}}, hfind) :
        {M.acct_height(
           M.ledger_emb_recv_found(_, accts, sends, nid, to, sid, 2n+M.accts_get_height(accts, to), True{}, True{}, True{}, False{}, False{}),
           to) == 2n+M.accts_get_height(accts, to) : Nat}
      %sym_t(Nat.is_eq(to, to), Arith.nat_eq_refl(to)) :
        {M.acct_height(
           M.ledger_emb_recv_addr(_, accts, sends, nid, to, fr, sid, 2n+M.accts_get_height(accts, to), 1n+ap, False{}, True{}, True{}, False{}, False{}),
           to) == 2n+M.accts_get_height(accts, to) : Nat}
      %sym_t(Nat.is_eq(2n+M.accts_get_height(accts, to), 2n+M.accts_get_height(accts, to)),
             Arith.nat_eq_refl(2n+M.accts_get_height(accts, to))) :
        {M.acct_height(
           M.ledger_emb_apply_ht(_, M.EmbRefundContract{1n+ap}, accts, sends, nid, to, fr, sid),
           to) == 2n+M.accts_get_height(accts, to) : Nat}
      accts_advance_refund_height_same(accts, to)

law emb_contract_refund_height_rejected:
  for +l: M.Ledger
  for +sid: Nat
  for +fr: Nat
  for +to: Nat
  for +ap: Nat
  for +h: Nat
  for hfind: {M.find_send(l, sid) == Some{M.SRec{sid, fr, to, 1n+ap, True{}, False{}}} : Maybe<&2, M.SendRec>}
  for hne: {Nat.is_eq(h, 2n+M.acct_height(l, to)) == False{} : Bool}
  {M.ledger_emb_receive(l, to, sid, h, True{}, True{}, True{}, False{}, False{}) == l : M.Ledger}

def emb_contract_refund_height_rejected(l, sid, fr, to, ap, h, hfind, hne):
  match l:
    case M.Led{+accts, +sends, nid}:
      %Equal.sym(Maybe<&2, M.SendRec>, M.sends_find(sends, sid), Some{M.SRec{sid, fr, to, 1n+ap, True{}, False{}}}, hfind) :
        {M.ledger_emb_recv_found(_, accts, sends, nid, to, sid, h, True{}, True{}, True{}, False{}, False{}) ==
         M.Led{accts, sends, nid} : M.Ledger}
      %sym_t(Nat.is_eq(to, to), Arith.nat_eq_refl(to)) :
        {M.ledger_emb_recv_addr(_, accts, sends, nid, to, fr, sid, h, 1n+ap, False{}, True{}, True{}, False{}, False{}) ==
         M.Led{accts, sends, nid} : M.Ledger}
      %sym_f(Nat.is_eq(h, 2n+M.accts_get_height(accts, to)), hne) :
        {M.ledger_emb_apply_ht(_, M.EmbRefundContract{1n+ap}, accts, sends, nid, to, fr, sid) ==
         M.Led{accts, sends, nid} : M.Ledger}
      {==}

def Laws.account_heights_monotone(steps, l, a, sid, fr, to, amt, ap, h, rsp, demp):
  (steps_height_mono(steps, l, a),
    ((hfind =>
       dup_k(Maybe<&2, M.SendRec>, M.find_send(l, sid), Some{M.SRec{sid, fr, to, amt, True{}, False{}}},
         {M.acct_height(M.ledger_emb_receive(l, to, sid, 1n+M.acct_height(l, to), True{}, True{}, True{}, True{}, False{}), to) ==
          1n+M.acct_height(l, to) : Nat}
         & ({Nat.is_eq(h, 1n+M.acct_height(l, to)) == False{} : Bool} ->
            {M.ledger_emb_receive(l, to, sid, h, True{}, True{}, True{}, True{}, False{}) == l : M.Ledger}),
         hfind)(hf1 => hf2 =>
           (emb_deposit_height_admitted(l, sid, fr, to, amt, hf1),
            (hne => emb_deposit_height_rejected(l, sid, fr, to, amt, h, hf2, hne))))),
     (hfind =>
       dup_k(Maybe<&2, M.SendRec>, M.find_send(l, sid), Some{M.SRec{sid, fr, to, 1n+ap, True{}, False{}}},
         {M.acct_height(M.ledger_emb_receive(l, to, sid, 2n+M.acct_height(l, to), True{}, rsp, False{}, demp, False{}), to) ==
          2n+M.acct_height(l, to) : Nat}
         & ({Nat.is_eq(h, 2n+M.acct_height(l, to)) == False{} : Bool} ->
            {M.ledger_emb_receive(l, to, sid, h, True{}, rsp, False{}, demp, False{}) == l : M.Ledger})
         & {M.acct_height(M.ledger_emb_receive(l, to, sid, 2n+M.acct_height(l, to), True{}, True{}, True{}, False{}, False{}), to) ==
            2n+M.acct_height(l, to) : Nat}
         & ({Nat.is_eq(h, 2n+M.acct_height(l, to)) == False{} : Bool} ->
            {M.ledger_emb_receive(l, to, sid, h, True{}, True{}, True{}, False{}, False{}) == l : M.Ledger}),
         hfind)(hf12 => hf34 =>
           dup_k(Maybe<&2, M.SendRec>, M.find_send(l, sid), Some{M.SRec{sid, fr, to, 1n+ap, True{}, False{}}},
             {M.acct_height(M.ledger_emb_receive(l, to, sid, 2n+M.acct_height(l, to), True{}, rsp, False{}, demp, False{}), to) ==
              2n+M.acct_height(l, to) : Nat}
             & ({Nat.is_eq(h, 2n+M.acct_height(l, to)) == False{} : Bool} ->
                {M.ledger_emb_receive(l, to, sid, h, True{}, rsp, False{}, demp, False{}) == l : M.Ledger})
             & {M.acct_height(M.ledger_emb_receive(l, to, sid, 2n+M.acct_height(l, to), True{}, True{}, True{}, False{}, False{}), to) ==
                2n+M.acct_height(l, to) : Nat}
             & ({Nat.is_eq(h, 2n+M.acct_height(l, to)) == False{} : Bool} ->
                {M.ledger_emb_receive(l, to, sid, h, True{}, True{}, True{}, False{}, False{}) == l : M.Ledger}),
             hf12)(hf1 => hf2 =>
               dup_k(Maybe<&2, M.SendRec>, M.find_send(l, sid), Some{M.SRec{sid, fr, to, 1n+ap, True{}, False{}}},
                 {M.acct_height(M.ledger_emb_receive(l, to, sid, 2n+M.acct_height(l, to), True{}, rsp, False{}, demp, False{}), to) ==
                  2n+M.acct_height(l, to) : Nat}
                 & ({Nat.is_eq(h, 2n+M.acct_height(l, to)) == False{} : Bool} ->
                    {M.ledger_emb_receive(l, to, sid, h, True{}, rsp, False{}, demp, False{}) == l : M.Ledger})
                 & {M.acct_height(M.ledger_emb_receive(l, to, sid, 2n+M.acct_height(l, to), True{}, True{}, True{}, False{}, False{}), to) ==
                    2n+M.acct_height(l, to) : Nat}
                 & ({Nat.is_eq(h, 2n+M.acct_height(l, to)) == False{} : Bool} ->
                    {M.ledger_emb_receive(l, to, sid, h, True{}, True{}, True{}, False{}, False{}) == l : M.Ledger}),
                 hf34)(hf3 => hf4 =>
                   (emb_user_refund_height_admitted(l, sid, fr, to, ap, rsp, demp, hf1),
                     ((hne => emb_user_refund_height_rejected(l, sid, fr, to, ap, h, rsp, demp, hf2, hne)),
                      (emb_contract_refund_height_admitted(l, sid, fr, to, ap, hf3),
                       (hne => emb_contract_refund_height_rejected(l, sid, fr, to, ap, h, hf4, hne)))))))))))

# =============================================================================
# Section 5: Hardening-Off Legacy Equivalence (Law 15)
# =============================================================================

law emb_off_eq_legacy_rollback:
  for is_emb: Bool
  for amt: Nat
  {M.rollback_embedded(False{}, is_emb, amt) == M.legacy_v0010_rollback(is_emb, amt) : M.EmbOutcome}

def emb_off_eq_legacy_rollback(is_emb, amt):
  match is_emb amt:
    case False{} 0n:
      {==}
    case False{} 1n+_:
      {==}
    case True{} 0n:
      {==}
    case True{} 1n+_:
      {==}

law emb_off_eq_legacy:
  for is_emb: Bool
  for data_empty: Bool
  for method_ok: Bool
  for amt: Nat
  {M.embedded_receive_outcome(False{}, is_emb, data_empty, method_ok, amt) ==
   M.legacy_v0010_emb_recv(is_emb, data_empty, method_ok, amt) : M.EmbOutcome}

def emb_off_eq_legacy(is_emb, data_empty, method_ok, amt):
  match data_empty method_ok:
    case True{} _:
      emb_off_eq_legacy_rollback(is_emb, amt)
    case False{} True{}:
      {==}
    case False{} False{}:
      emb_off_eq_legacy_rollback(is_emb, amt)

law pow_pos_eq_legacy:
  for +mod_w: Nat
  for d: Nat
  {M.h_pow_target_unsigned(mod_w, d) == M.legacy_v0010_pow_pos(mod_w, d) : Nat}

def pow_pos_eq_legacy(mod_w, d):
  match d:
    case 0n:
      {==}
    case 1n+0n:
      {==}
    case 1n+1n+_:
      {==}

law pow_neg_eq_legacy:
  for +mod_w: Nat
  for m: Nat
  {M.h_pow_legacy_neg(mod_w, m) == M.legacy_v0010_pow_neg(mod_w, m) : Nat}

def pow_neg_eq_legacy(mod_w, m):
  match m:
    case 0n:
      {==}
    case 1n+0n:
      {==}
    case 1n+1n+_:
      {==}

law pow_target_branch_eq_legacy:
  for is_low: Bool
  for +mod_w: Nat
  for +d: Nat
  {M.h_pow_legacy_dispatch(is_low, mod_w, d) == M.legacy_v0010_pow_target_branch(is_low, mod_w, d) : Nat}

def pow_target_branch_eq_legacy(is_low, mod_w, d):
  match is_low:
    case True{}:
      pow_pos_eq_legacy(mod_w, d)
    case False{}:
      pow_neg_eq_legacy(mod_w, Nat.sub(mod_w, d))

law pow_off_eq_legacy:
  for +half_w: Nat
  for d: Nat
  for +v: Nat
  {M.h_pow_check(False{}, half_w, d, v) == M.legacy_v0010_pow_check(half_w, d, v) : Bool}

def pow_off_eq_legacy(half_w, d, v):
  match d:
    case 0n:
      {==}
    case 1n+ +dp:
      cong(Nat, Bool,
        M.h_pow_target_legacy(half_w, 1n+dp),
        M.legacy_v0010_pow_target(half_w, 1n+dp),
        t => Nat.is_le(t, v),
        pow_target_branch_eq_legacy(Nat.is_lt(1n+dp, half_w), Nat.add(half_w, half_w), 1n+dp))

law gated_off_eq_legacy:
  for r: M.HardeningRule
  {M.gated_step(False{}, r) == M.frozen_legacy_v0010_step(r) : M.RuleOutcome}

def gated_off_eq_legacy(r):
  match r:
    case M.RuleEmbeddedRefund{is_emb, data_empty, method_ok, amt}:
      cong(M.EmbOutcome, M.RuleOutcome,
        M.embedded_receive_outcome(False{}, is_emb, data_empty, method_ok, amt),
        M.legacy_v0010_emb_recv(is_emb, data_empty, method_ok, amt),
        o => M.ROEmb{o},
        emb_off_eq_legacy(is_emb, data_empty, method_ok, amt))
    case M.RulePowTarget{half_w, d, v}:
      cong(Bool, M.RuleOutcome,
        M.h_pow_check(False{}, half_w, d, v),
        M.legacy_v0010_pow_check(half_w, d, v),
        b => M.ROBool{b},
        pow_off_eq_legacy(half_w, d, v))
    case M.RuleRecency{_, _, _}:
      {==}
    case M.RuleHtlcSendLen{_}:
      {==}
    case M.RuleStakeCancelRepeat{_}:
      {==}
    case M.RuleEpochTerms{_, _}:
      {==}
    case M.RuleBridgeRedeemPair{_, _, _}:
      {==}

def Laws.hardening_off_equals_legacy_step(r, ap, k, now, settled, live, redeemable):
  (gated_off_eq_legacy(r),
    ({==},
     ({==},
      ({==},
       ({==},
        ({==},
         ((hne => hne),
          ({==},
           ({==},
            ({==},
             ({==},
              {==})))))))))))

# =============================================================================
# Section 6: Composed Verifier Soundness (Law 16)
# =============================================================================

law verify_send_accept_bal:
  for bal_ok: Bool
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +signer: Nat
  for +to: Nat
  for +amt: Nat
  for +l_next: M.Ledger
  for hbal: {M.send_balance_ok(M.accts_get_bal(accts, signer), amt) == bal_ok : Bool}
  for hacc: {M.verify_dispatch_ledger(M.ledger_send_bal(bal_ok, accts, sends, nid, signer, to, amt)) ==
             M.VAccept{l_next} : M.VerifyRes}
  {M.acct_height(l_next, signer) == 1n+M.accts_get_height(accts, signer) : Nat}
  & {M.ledger_total_value(l_next) == Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def verify_send_accept_bal(bal_ok, accts, sends, nid, signer, to, amt, l_next, hbal, hacc):
  match bal_ok:
    case False{}:
      Arith.absurd(
        {M.acct_height(l_next, signer) == 1n+M.accts_get_height(accts, signer) : Nat}
        & {M.ledger_total_value(l_next) == Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat},
        vreject_ne_vaccept(l_next, hacc))
    case True{}:
      +l1 = {M.Led{M.accts_debit_go(accts, signer, M.send_debit_amount(amt), True{}), M.SRec{nid, signer, to, amt, M.send_initial_confirmed(), False{}} <> sends, 1n+nid} : M.Ledger}
      e_l = Equal.sym(M.Ledger, l1, l_next, vaccept_inj(l1, l_next, hacc))
      dup_k(M.Ledger, l_next, l1,
        {M.acct_height(l_next, signer) == 1n+M.accts_get_height(accts, signer) : Nat}
        & {M.ledger_total_value(l_next) == Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat},
        e_l)(e1 => e2 =>
          (Equal.trans(Nat, M.acct_height(l_next, signer), M.acct_height(l1, signer), 1n+M.accts_get_height(accts, signer),
             cong(M.Ledger, Nat, l_next, l1, x => M.acct_height(x, signer), e1),
             accts_debit_get_height(accts, signer, amt)),
           Equal.trans(Nat, M.ledger_total_value(l_next), M.ledger_total_value(l1),
             Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)),
             cong(M.Ledger, Nat, l_next, l1, M.ledger_total_value, e2),
             send_preserves_total_bal(True{}, accts, sends, nid, signer, to, amt, hbal))))

law verify_send_accept_ht:
  for ht_ok: Bool
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +signer: Nat
  for +to: Nat
  for +amt: Nat
  for +l_next: M.Ledger
  for hacc: {M.verify_dispatch_ledger(M.ledger_send_ht(ht_ok, accts, sends, nid, signer, to, amt)) ==
             M.VAccept{l_next} : M.VerifyRes}
  {M.acct_height(l_next, signer) == 1n+M.accts_get_height(accts, signer) : Nat}
  & {M.ledger_total_value(l_next) == Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def verify_send_accept_ht(ht_ok, accts, sends, nid, signer, to, amt, l_next, hacc):
  match ht_ok:
    case False{}:
      Arith.absurd(
        {M.acct_height(l_next, signer) == 1n+M.accts_get_height(accts, signer) : Nat}
        & {M.ledger_total_value(l_next) == Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat},
        vreject_ne_vaccept(l_next, hacc))
    case True{}:
      verify_send_accept_bal(M.send_balance_ok(M.accts_get_bal(accts, signer), amt), accts, sends, nid, signer, to, amt, l_next, {==}, hacc)

law verify_recv_accept_already:
  for already: Bool
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +signer: Nat
  for +sid: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +conf: Bool
  for +l_next: M.Ledger
  for hfind: {M.sends_find(sends, sid) == Some{M.SRec{sid, fr, to, amt, conf, already}} : Maybe<&2, M.SendRec>}
  for hacc: {M.verify_dispatch_ledger(M.ledger_recv_already(already, accts, sends, nid, signer, sid, amt)) ==
             M.VAccept{l_next} : M.VerifyRes}
  {M.acct_height(l_next, signer) == 1n+M.accts_get_height(accts, signer) : Nat}
  & {M.ledger_total_value(l_next) == Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def verify_recv_accept_already(already, accts, sends, nid, signer, sid, fr, to, amt, conf, l_next, hfind, hacc):
  match already:
    case True{}:
      Arith.absurd(
        {M.acct_height(l_next, signer) == 1n+M.accts_get_height(accts, signer) : Nat}
        & {M.ledger_total_value(l_next) == Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat},
        vreject_ne_vaccept(l_next, hacc))
    case False{}:
      +l1 = {M.Led{M.accts_credit_go(accts, signer, amt, True{}), M.sends_mark_received(sends, sid), nid} : M.Ledger}
      e_l = Equal.sym(M.Ledger, l1, l_next, vaccept_inj(l1, l_next, hacc))
      dup_k(M.Ledger, l_next, l1,
        {M.acct_height(l_next, signer) == 1n+M.accts_get_height(accts, signer) : Nat}
        & {M.ledger_total_value(l_next) == Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat},
        e_l)(e1 => e2 =>
          (Equal.trans(Nat, M.acct_height(l_next, signer), M.acct_height(l1, signer), 1n+M.accts_get_height(accts, signer),
             cong(M.Ledger, Nat, l_next, l1, x => M.acct_height(x, signer), e1),
             accts_credit_get_height_same(accts, signer, amt)),
           Equal.trans(Nat, M.ledger_total_value(l_next), M.ledger_total_value(l1),
             Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)),
             cong(M.Ledger, Nat, l_next, l1, M.ledger_total_value, e2),
             recv_preserves_total_already(False{}, accts, sends, nid, signer, sid, fr, to, amt, conf, hfind))))

law verify_recv_accept_addr:
  for addr_ok: Bool
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +signer: Nat
  for +sid: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +conf: Bool
  for +rcvd: Bool
  for +l_next: M.Ledger
  for hfind: {M.sends_find(sends, sid) == Some{M.SRec{sid, fr, to, amt, conf, rcvd}} : Maybe<&2, M.SendRec>}
  for hacc: {M.verify_dispatch_ledger(M.ledger_recv_addr(addr_ok, accts, sends, nid, signer, sid, amt, rcvd)) ==
             M.VAccept{l_next} : M.VerifyRes}
  {M.acct_height(l_next, signer) == 1n+M.accts_get_height(accts, signer) : Nat}
  & {M.ledger_total_value(l_next) == Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def verify_recv_accept_addr(addr_ok, accts, sends, nid, signer, sid, fr, to, amt, conf, rcvd, l_next, hfind, hacc):
  match addr_ok:
    case False{}:
      Arith.absurd(
        {M.acct_height(l_next, signer) == 1n+M.accts_get_height(accts, signer) : Nat}
        & {M.ledger_total_value(l_next) == Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat},
        vreject_ne_vaccept(l_next, hacc))
    case True{}:
      verify_recv_accept_already(rcvd, accts, sends, nid, signer, sid, fr, to, amt, conf, l_next, hfind, hacc)

law verify_recv_accept_conf:
  for conf_ok: Bool
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +signer: Nat
  for +sid: Nat
  for +fr: Nat
  for +to: Nat
  for +amt: Nat
  for +conf: Bool
  for +rcvd: Bool
  for +strict: Bool
  for +l_next: M.Ledger
  for hfind: {M.sends_find(sends, sid) == Some{M.SRec{sid, fr, to, amt, conf, rcvd}} : Maybe<&2, M.SendRec>}
  for hacc: {M.verify_dispatch_ledger(M.ledger_recv_conf(conf_ok, accts, sends, nid, signer, sid, to, amt, rcvd, strict)) ==
             M.VAccept{l_next} : M.VerifyRes}
  {M.acct_height(l_next, signer) == 1n+M.accts_get_height(accts, signer) : Nat}
  & {M.ledger_total_value(l_next) == Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def verify_recv_accept_conf(conf_ok, accts, sends, nid, signer, sid, fr, to, amt, conf, rcvd, strict, l_next, hfind, hacc):
  match conf_ok:
    case False{}:
      Arith.absurd(
        {M.acct_height(l_next, signer) == 1n+M.accts_get_height(accts, signer) : Nat}
        & {M.ledger_total_value(l_next) == Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat},
        vreject_ne_vaccept(l_next, hacc))
    case True{}:
      verify_recv_accept_addr(M.recv_addressee_ok(strict, signer, to), accts, sends, nid, signer, sid, fr, to, amt, conf, rcvd, l_next, hfind, hacc)

law verify_recv_accept_found:
  for ms: Maybe<&2, M.SendRec>
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +signer: Nat
  for +sid: Nat
  for +strict: Bool
  for +l_next: M.Ledger
  for hms: {M.sends_find(sends, sid) == ms : Maybe<&2, M.SendRec>}
  for hacc: {M.verify_dispatch_ledger(M.ledger_recv_found(ms, accts, sends, nid, signer, sid, strict)) ==
             M.VAccept{l_next} : M.VerifyRes}
  {M.acct_height(l_next, signer) == 1n+M.accts_get_height(accts, signer) : Nat}
  & {M.ledger_total_value(l_next) == Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def verify_recv_accept_found(ms, accts, sends, nid, signer, sid, strict, l_next, hms, hacc):
  match ms:
    case None{}:
      Arith.absurd(
        {M.acct_height(l_next, signer) == 1n+M.accts_get_height(accts, signer) : Nat}
        & {M.ledger_total_value(l_next) == Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat},
        vreject_ne_vaccept(l_next, hacc))
    case Some{M.SRec{+fid, +fr, +to, +amt, +conf, +rcvd}}:
      dup_k(Maybe<&2, M.SendRec>, M.sends_find(sends, sid), Some{M.SRec{fid, fr, to, amt, conf, rcvd}},
        {M.acct_height(l_next, signer) == 1n+M.accts_get_height(accts, signer) : Nat}
        & {M.ledger_total_value(l_next) == Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}, hms)(hm1 => hm2 =>
          e_id = sends_find_id_eq(sends, sid, fid, fr, to, amt, conf, rcvd, hm1)
          hf_sid = Equal.trans(Maybe<&2, M.SendRec>, M.sends_find(sends, sid),
            Some{M.SRec{fid, fr, to, amt, conf, rcvd}}, Some{M.SRec{sid, fr, to, amt, conf, rcvd}},
            hm2, cong(Nat, Maybe<&2, M.SendRec>, fid, sid, x => Some{M.SRec{x, fr, to, amt, conf, rcvd}}, e_id))
          verify_recv_accept_conf(M.recv_check_confirmed(conf), accts, sends, nid, signer, sid, fr, to, amt, conf, rcvd, strict, l_next, hf_sid, hacc))

law verify_recv_accept_ht:
  for ht_ok: Bool
  for +accts: List<&2, M.Acct>
  for +sends: List<&2, M.SendRec>
  for +nid: Nat
  for +signer: Nat
  for +sid: Nat
  for +strict: Bool
  for +l_next: M.Ledger
  for hacc: {M.verify_dispatch_ledger(M.ledger_recv_ht(ht_ok, accts, sends, nid, signer, sid, strict)) ==
             M.VAccept{l_next} : M.VerifyRes}
  {M.acct_height(l_next, signer) == 1n+M.accts_get_height(accts, signer) : Nat}
  & {M.ledger_total_value(l_next) == Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat}

def verify_recv_accept_ht(ht_ok, accts, sends, nid, signer, sid, strict, l_next, hacc):
  match ht_ok:
    case False{}:
      Arith.absurd(
        {M.acct_height(l_next, signer) == 1n+M.accts_get_height(accts, signer) : Nat}
        & {M.ledger_total_value(l_next) == Nat.add(M.sum_balances(accts), M.sum_unreceived(sends)) : Nat},
        vreject_ne_vaccept(l_next, hacc))
    case True{}:
      verify_recv_accept_found(M.sends_find(sends, sid), accts, sends, nid, signer, sid, strict, l_next, {==}, hacc)

law verify_ledger_accept_inv:
  for l: M.Ledger
  for +blk: M.VerifierBlock
  for +l_next: M.Ledger
  for hacc: {M.verify_dispatch_ledger(M.verify_ledger_step(l, blk)) == M.VAccept{l_next} : M.VerifyRes}
  {M.acct_height(l_next, M.vblk_signer(blk)) == 1n+M.acct_height(l, M.vblk_signer(blk)) : Nat}
  & {M.ledger_total_value(l_next) == M.ledger_total_value(l) : Nat}

def verify_ledger_accept_inv(l, blk, l_next, hacc):
  match l blk:
    case M.Led{+accts, sends, nid} M.VSend{+signer, to, amt, h, _, _, _}:
      verify_send_accept_ht(M.send_height_ok(h, M.accts_get_height(accts, signer)), accts, sends, nid, signer, to, amt, l_next, hacc)
    case M.Led{+accts, sends, nid} M.VRecv{+signer, sid, h, strict, _, _, _}:
      verify_recv_accept_ht(M.recv_height_ok(h, M.accts_get_height(accts, signer)), accts, sends, nid, signer, sid, strict, l_next, hacc)

law verify_pow_implies:
  for pow_req: Bool
  for +pow_target: Nat
  for +pow_val: Nat
  for hw: {M.verify_pow_ok(pow_req, pow_target, pow_val) == True{} : Bool}
  for hreq: {pow_req == True{} : Bool}
  {Nat.is_le(pow_target, pow_val) == True{} : Bool}

def verify_pow_implies(pow_req, pow_target, pow_val, hw, hreq):
  match pow_req:
    case False{}:
      Arith.absurd({Nat.is_le(pow_target, pow_val) == True{} : Bool}, Arith.bool_false_ne_true(hreq))
    case True{}:
      hw

law verify_recency_implies:
  for dp_on: Bool
  for is_emb: Bool
  for +canon_ok: Bool
  for +ma_recent: Bool
  for hr: {M.verify_recency_ok(dp_on, is_emb, canon_ok, ma_recent) == True{} : Bool}
  for hdp: {dp_on == True{} : Bool}
  for huser: {is_emb == False{} : Bool}
  {ma_recent == True{} : Bool}

def verify_recency_implies(dp_on, is_emb, canon_ok, ma_recent, hr, hdp, huser):
  match dp_on is_emb:
    case False{} _:
      Arith.absurd({ma_recent == True{} : Bool}, Arith.bool_false_ne_true(hdp))
    case True{} True{}:
      Arith.absurd({ma_recent == True{} : Bool}, Arith.bool_true_ne_false(huser))
    case True{} False{}:
      Arith.bool_and_elim_r(canon_ok, ma_recent, hr)

law verify_checks_accept:
  for checks_ok: Bool
  for +l: M.Ledger
  for +blk: M.VerifierBlock
  for +plasma_cap: Nat
  for +pow_req: Bool
  for +pow_target: Nat
  for +dp_on: Bool
  for +canon_ok: Bool
  for +ma_recent: Bool
  for +l_next: M.Ledger
  for hchk: {Bool.and(M.verify_plasma_ok(M.vblk_plasma(blk), plasma_cap),
               Bool.and(M.verify_pow_ok(pow_req, pow_target, M.vblk_pow_val(blk)),
                 Bool.and(M.verify_canon_ok(canon_ok),
                   M.verify_recency_ok(dp_on, M.vblk_is_emb(blk), canon_ok, ma_recent)))) == checks_ok : Bool}
  for hacc: {M.verify_dispatch_checks(checks_ok, l, blk) == M.VAccept{l_next} : M.VerifyRes}
  {M.acct_height(l_next, M.vblk_signer(blk)) == 1n+M.acct_height(l, M.vblk_signer(blk)) : Nat}
  & {Nat.is_le(M.vblk_plasma(blk), plasma_cap) == True{} : Bool}
  & ({pow_req == True{} : Bool} ->
     {Nat.is_le(pow_target, M.vblk_pow_val(blk)) == True{} : Bool})
  & {canon_ok == True{} : Bool}
  & ({dp_on == True{} : Bool} ->
     {M.vblk_is_emb(blk) == False{} : Bool} ->
     {ma_recent == True{} : Bool})
  & {M.ledger_total_value(l_next) == M.ledger_total_value(l) : Nat}

def verify_checks_accept(checks_ok, l, blk, plasma_cap, pow_req, pow_target, dp_on, canon_ok, ma_recent, l_next, hchk, hacc):
  match checks_ok:
    case False{}:
      Arith.absurd(
        {M.acct_height(l_next, M.vblk_signer(blk)) == 1n+M.acct_height(l, M.vblk_signer(blk)) : Nat}
        & {Nat.is_le(M.vblk_plasma(blk), plasma_cap) == True{} : Bool}
        & ({pow_req == True{} : Bool} -> {Nat.is_le(pow_target, M.vblk_pow_val(blk)) == True{} : Bool})
        & {canon_ok == True{} : Bool}
        & ({dp_on == True{} : Bool} -> {M.vblk_is_emb(blk) == False{} : Bool} -> {ma_recent == True{} : Bool})
        & {M.ledger_total_value(l_next) == M.ledger_total_value(l) : Nat},
        vreject_ne_vaccept(l_next, hacc))
    case True{}:
      and_k(M.verify_plasma_ok(M.vblk_plasma(blk), plasma_cap),
        Bool.and(M.verify_pow_ok(pow_req, pow_target, M.vblk_pow_val(blk)),
          Bool.and(M.verify_canon_ok(canon_ok),
            M.verify_recency_ok(dp_on, M.vblk_is_emb(blk), canon_ok, ma_recent))),
        {M.acct_height(l_next, M.vblk_signer(blk)) == 1n+M.acct_height(l, M.vblk_signer(blk)) : Nat}
        & {Nat.is_le(M.vblk_plasma(blk), plasma_cap) == True{} : Bool}
        & ({pow_req == True{} : Bool} -> {Nat.is_le(pow_target, M.vblk_pow_val(blk)) == True{} : Bool})
        & {canon_ok == True{} : Bool}
        & ({dp_on == True{} : Bool} -> {M.vblk_is_emb(blk) == False{} : Bool} -> {ma_recent == True{} : Bool})
        & {M.ledger_total_value(l_next) == M.ledger_total_value(l) : Nat},
        hchk)(hp => hwcr =>
          and_k(M.verify_pow_ok(pow_req, pow_target, M.vblk_pow_val(blk)),
            Bool.and(M.verify_canon_ok(canon_ok),
              M.verify_recency_ok(dp_on, M.vblk_is_emb(blk), canon_ok, ma_recent)),
            {M.acct_height(l_next, M.vblk_signer(blk)) == 1n+M.acct_height(l, M.vblk_signer(blk)) : Nat}
            & {Nat.is_le(M.vblk_plasma(blk), plasma_cap) == True{} : Bool}
            & ({pow_req == True{} : Bool} -> {Nat.is_le(pow_target, M.vblk_pow_val(blk)) == True{} : Bool})
            & {canon_ok == True{} : Bool}
            & ({dp_on == True{} : Bool} -> {M.vblk_is_emb(blk) == False{} : Bool} -> {ma_recent == True{} : Bool})
            & {M.ledger_total_value(l_next) == M.ledger_total_value(l) : Nat},
            hwcr)(hw => hcr =>
              and_k(M.verify_canon_ok(canon_ok),
                M.verify_recency_ok(dp_on, M.vblk_is_emb(blk), canon_ok, ma_recent),
                {M.acct_height(l_next, M.vblk_signer(blk)) == 1n+M.acct_height(l, M.vblk_signer(blk)) : Nat}
                & {Nat.is_le(M.vblk_plasma(blk), plasma_cap) == True{} : Bool}
                & ({pow_req == True{} : Bool} -> {Nat.is_le(pow_target, M.vblk_pow_val(blk)) == True{} : Bool})
                & {canon_ok == True{} : Bool}
                & ({dp_on == True{} : Bool} -> {M.vblk_is_emb(blk) == False{} : Bool} -> {ma_recent == True{} : Bool})
                & {M.ledger_total_value(l_next) == M.ledger_total_value(l) : Nat},
                hcr)(hc => hr =>
                  pair_elim(
                    {M.acct_height(l_next, M.vblk_signer(blk)) == 1n+M.acct_height(l, M.vblk_signer(blk)) : Nat},
                    {M.ledger_total_value(l_next) == M.ledger_total_value(l) : Nat},
                    {M.acct_height(l_next, M.vblk_signer(blk)) == 1n+M.acct_height(l, M.vblk_signer(blk)) : Nat}
                    & {Nat.is_le(M.vblk_plasma(blk), plasma_cap) == True{} : Bool}
                    & ({pow_req == True{} : Bool} -> {Nat.is_le(pow_target, M.vblk_pow_val(blk)) == True{} : Bool})
                    & {canon_ok == True{} : Bool}
                    & ({dp_on == True{} : Bool} -> {M.vblk_is_emb(blk) == False{} : Bool} -> {ma_recent == True{} : Bool})
                    & {M.ledger_total_value(l_next) == M.ledger_total_value(l) : Nat},
                    verify_ledger_accept_inv(l, blk, l_next, hacc),
                    h_ht => h_tot =>
                      (h_ht,
                        (hp,
                         ((hreq => verify_pow_implies(pow_req, pow_target, M.vblk_pow_val(blk), hw, hreq)),
                          (hc,
                           ((hdp => huser => verify_recency_implies(dp_on, M.vblk_is_emb(blk), canon_ok, ma_recent, hr, hdp, huser)),
                            h_tot)))))))))

law verify_non_canon_rejects:
  for l: M.Ledger
  for +blk: M.VerifierBlock
  for +plasma_cap: Nat
  for +pow_req: Bool
  for +pow_target: Nat
  for +dp_on: Bool
  for +ma_recent: Bool
  {M.verify_block(l, blk, plasma_cap, pow_req, pow_target, dp_on, False{}, ma_recent) == M.VReject{} : M.VerifyRes}

def verify_non_canon_rejects(l, blk, plasma_cap, pow_req, pow_target, dp_on, ma_recent):
  e1 = bool_and_false_r(
    M.verify_pow_ok(pow_req, pow_target, M.vblk_pow_val(blk)),
    Bool.and(M.verify_canon_ok(False{}), M.verify_recency_ok(dp_on, M.vblk_is_emb(blk), False{}, ma_recent)),
    {==})
  e2 = bool_and_false_r(
    M.verify_plasma_ok(M.vblk_plasma(blk), plasma_cap),
    Bool.and(M.verify_pow_ok(pow_req, pow_target, M.vblk_pow_val(blk)),
      Bool.and(M.verify_canon_ok(False{}), M.verify_recency_ok(dp_on, M.vblk_is_emb(blk), False{}, ma_recent))),
    e1)
  %sym_f(
    Bool.and(M.verify_plasma_ok(M.vblk_plasma(blk), plasma_cap),
      Bool.and(M.verify_pow_ok(pow_req, pow_target, M.vblk_pow_val(blk)),
        Bool.and(M.verify_canon_ok(False{}), M.verify_recency_ok(dp_on, M.vblk_is_emb(blk), False{}, ma_recent)))),
    e2) :
    {M.verify_dispatch_checks(_, l, blk) == M.VReject{} : M.VerifyRes}
  {==}

law verify_emb_recency_exempt_dp:
  for dp_on: Bool
  for l: M.Ledger
  for +blk: M.VerifierBlock
  for +plasma_cap: Nat
  for +pow_req: Bool
  for +pow_target: Nat
  for hemb: {M.vblk_is_emb(blk) == True{} : Bool}
  {M.verify_block(l, blk, plasma_cap, pow_req, pow_target, dp_on, True{}, False{}) ==
   M.verify_block(l, blk, plasma_cap, pow_req, pow_target, dp_on, True{}, True{}) : M.VerifyRes}

def verify_emb_recency_exempt_dp(dp_on, l, blk, plasma_cap, pow_req, pow_target, hemb):
  match dp_on:
    case False{}:
      {==}
    case True{}:
      %sym_t(M.vblk_is_emb(blk), hemb) :
        {M.verify_dispatch_checks(
           Bool.and(M.verify_plasma_ok(M.vblk_plasma(blk), plasma_cap),
             Bool.and(M.verify_pow_ok(pow_req, pow_target, M.vblk_pow_val(blk)),
               Bool.and(M.verify_canon_ok(True{}), M.verify_recency_ok(True{}, _, True{}, False{})))),
           l, blk) ==
         M.verify_dispatch_checks(
           Bool.and(M.verify_plasma_ok(M.vblk_plasma(blk), plasma_cap),
             Bool.and(M.verify_pow_ok(pow_req, pow_target, M.vblk_pow_val(blk)),
               Bool.and(M.verify_canon_ok(True{}), M.verify_recency_ok(True{}, _, True{}, True{})))),
           l, blk) : M.VerifyRes}
      {==}

def Laws.verify_accept_implies_invariants(l, blk, plasma_cap, pow_req, pow_target, dp_on, canon_ok, ma_recent, l_next):
  ((hacc =>
     verify_checks_accept(
       Bool.and(M.verify_plasma_ok(M.vblk_plasma(blk), plasma_cap),
         Bool.and(M.verify_pow_ok(pow_req, pow_target, M.vblk_pow_val(blk)),
           Bool.and(M.verify_canon_ok(canon_ok),
             M.verify_recency_ok(dp_on, M.vblk_is_emb(blk), canon_ok, ma_recent)))),
       l, blk, plasma_cap, pow_req, pow_target, dp_on, canon_ok, ma_recent, l_next, {==}, hacc)),
   (verify_non_canon_rejects(l, blk, plasma_cap, pow_req, pow_target, dp_on, ma_recent),
    ({==},
     (hemb => verify_emb_recency_exempt_dp(dp_on, l, blk, plasma_cap, pow_req, pow_target, hemb)))))

# =============================================================================
# Section 7: Token.Burn() Supply Underflow Guard (Law 17, PR #359)
# =============================================================================

law token_burn_refuse_total:
  for +total_supply: Nat
  for +max_supply: Nat
  for +is_mintable: Bool
  for +burn_amt: Nat
  for hlt: {Nat.is_lt(total_supply, burn_amt) == True{} : Bool}
  {M.token_burn(total_supply, max_supply, is_mintable, burn_amt) ==
   M.TBRes{M.TBErrUnderflow{}, total_supply, max_supply} : M.TokenBurnRes}

def token_burn_refuse_total(total_supply, max_supply, is_mintable, burn_amt, hlt):
  hf = Arith.nat_le_false_of_lt(total_supply, burn_amt, hlt)
  %sym_f(Nat.is_le(burn_amt, total_supply), hf) :
    {M.token_burn_total_step(_, total_supply, max_supply, is_mintable, burn_amt) ==
     M.TBRes{M.TBErrUnderflow{}, total_supply, max_supply} : M.TokenBurnRes}
  {==}

law token_burn_refuse_max_step:
  for tot_ok: Bool
  for +total_supply: Nat
  for +max_supply: Nat
  for +burn_amt: Nat
  for hlt: {Nat.is_lt(max_supply, burn_amt) == True{} : Bool}
  {M.token_burn_total_step(tot_ok, total_supply, max_supply, False{}, burn_amt) ==
   M.TBRes{M.TBErrUnderflow{}, total_supply, max_supply} : M.TokenBurnRes}

def token_burn_refuse_max_step(tot_ok, total_supply, max_supply, burn_amt, hlt):
  match tot_ok:
    case False{}:
      {==}
    case True{}:
      hf = Arith.nat_le_false_of_lt(max_supply, burn_amt, hlt)
      %sym_f(Nat.is_le(burn_amt, max_supply), hf) :
        {M.token_burn_max_step(_, total_supply, Nat.sub(total_supply, burn_amt), max_supply, burn_amt) ==
         M.TBRes{M.TBErrUnderflow{}, total_supply, max_supply} : M.TokenBurnRes}
      {==}

law token_burn_refuse_max:
  for +total_supply: Nat
  for +max_supply: Nat
  for +burn_amt: Nat
  for hlt: {Nat.is_lt(max_supply, burn_amt) == True{} : Bool}
  {M.token_burn(total_supply, max_supply, False{}, burn_amt) ==
   M.TBRes{M.TBErrUnderflow{}, total_supply, max_supply} : M.TokenBurnRes}

def token_burn_refuse_max(total_supply, max_supply, burn_amt, hlt):
  token_burn_refuse_max_step(M.token_burn_total_ok(total_supply, burn_amt), total_supply, max_supply, burn_amt, hlt)

law token_burn_conserve_max_step:
  for max_ok: Bool
  for +total_supply: Nat
  for +max_supply: Nat
  for +burn_amt: Nat
  for htot: {Nat.is_le(burn_amt, total_supply) == True{} : Bool}
  for hmax: {Nat.is_le(burn_amt, max_supply) == max_ok : Bool}
  for hok: {M.tb_status(M.token_burn_max_step(max_ok, total_supply, Nat.sub(total_supply, burn_amt), max_supply, burn_amt)) == M.TBOk{} : M.TokenBurnStatus}
  {Nat.add(M.tb_total_supply(M.token_burn_max_step(max_ok, total_supply, Nat.sub(total_supply, burn_amt), max_supply, burn_amt)), burn_amt) == total_supply : Nat}
  & ({False{} == False{} : Bool} ->
     {Nat.add(M.tb_max_supply(M.token_burn_max_step(max_ok, total_supply, Nat.sub(total_supply, burn_amt), max_supply, burn_amt)), burn_amt) == max_supply : Nat})
  & ({False{} == True{} : Bool} ->
     {M.tb_max_supply(M.token_burn_max_step(max_ok, total_supply, Nat.sub(total_supply, burn_amt), max_supply, burn_amt)) == max_supply : Nat})

def token_burn_conserve_max_step(max_ok, total_supply, max_supply, burn_amt, htot, hmax, hok):
  match max_ok:
    case False{}:
      Arith.absurd(
        {Nat.add(total_supply, burn_amt) == total_supply : Nat}
        & ({False{} == False{} : Bool} -> {Nat.add(max_supply, burn_amt) == max_supply : Nat})
        & ({False{} == True{} : Bool} -> {max_supply == max_supply : Nat}),
        tberr_ne_tbok(hok))
    case True{}:
      e_tot = Equal.trans(Nat, Nat.add(Nat.sub(total_supply, burn_amt), burn_amt), Nat.add(burn_amt, Nat.sub(total_supply, burn_amt)), total_supply,
        Arith.add_comm(Nat.sub(total_supply, burn_amt), burn_amt),
        Arith.nat_le_add_sub(total_supply, burn_amt, htot))
      e_max = Equal.trans(Nat, Nat.add(Nat.sub(max_supply, burn_amt), burn_amt), Nat.add(burn_amt, Nat.sub(max_supply, burn_amt)), max_supply,
        Arith.add_comm(Nat.sub(max_supply, burn_amt), burn_amt),
        Arith.nat_le_add_sub(max_supply, burn_amt, hmax))
      (e_tot,
        ((_ => e_max),
         (hft => Arith.absurd({Nat.sub(max_supply, burn_amt) == max_supply : Nat}, Arith.bool_false_ne_true(hft)))))

law token_burn_conserve_step:
  for tot_ok: Bool
  for is_mintable: Bool
  for +total_supply: Nat
  for +max_supply: Nat
  for +burn_amt: Nat
  for htot: {Nat.is_le(burn_amt, total_supply) == tot_ok : Bool}
  for hok: {M.tb_status(M.token_burn_total_step(tot_ok, total_supply, max_supply, is_mintable, burn_amt)) == M.TBOk{} : M.TokenBurnStatus}
  {Nat.add(M.tb_total_supply(M.token_burn_total_step(tot_ok, total_supply, max_supply, is_mintable, burn_amt)), burn_amt) == total_supply : Nat}
  & ({is_mintable == False{} : Bool} ->
     {Nat.add(M.tb_max_supply(M.token_burn_total_step(tot_ok, total_supply, max_supply, is_mintable, burn_amt)), burn_amt) == max_supply : Nat})
  & ({is_mintable == True{} : Bool} ->
     {M.tb_max_supply(M.token_burn_total_step(tot_ok, total_supply, max_supply, is_mintable, burn_amt)) == max_supply : Nat})

def token_burn_conserve_step(tot_ok, is_mintable, total_supply, max_supply, burn_amt, htot, hok):
  match tot_ok is_mintable:
    case False{} _:
      Arith.absurd(
        {Nat.add(total_supply, burn_amt) == total_supply : Nat}
        & ({is_mintable == False{} : Bool} -> {Nat.add(max_supply, burn_amt) == max_supply : Nat})
        & ({is_mintable == True{} : Bool} -> {max_supply == max_supply : Nat}),
        tberr_ne_tbok(hok))
    case True{} True{}:
      e_tot = Equal.trans(Nat, Nat.add(Nat.sub(total_supply, burn_amt), burn_amt), Nat.add(burn_amt, Nat.sub(total_supply, burn_amt)), total_supply,
        Arith.add_comm(Nat.sub(total_supply, burn_amt), burn_amt),
        Arith.nat_le_add_sub(total_supply, burn_amt, htot))
      (e_tot,
        ((htf => Arith.absurd({Nat.add(max_supply, burn_amt) == max_supply : Nat}, Arith.bool_true_ne_false(htf))),
         (_ => {==})))
    case True{} False{}:
      token_burn_conserve_max_step(M.token_burn_max_ok(max_supply, burn_amt), total_supply, max_supply, burn_amt, htot, {==}, hok)

law token_burn_ok_mintable:
  for +total_supply: Nat
  for +max_supply: Nat
  for +burn_amt: Nat
  for hle: {Nat.is_le(burn_amt, total_supply) == True{} : Bool}
  {M.tb_status(M.token_burn(total_supply, max_supply, True{}, burn_amt)) == M.TBOk{} : M.TokenBurnStatus}

def token_burn_ok_mintable(total_supply, max_supply, burn_amt, hle):
  %sym_t(Nat.is_le(burn_amt, total_supply), hle) :
    {M.tb_status(M.token_burn_total_step(_, total_supply, max_supply, True{}, burn_amt)) == M.TBOk{} : M.TokenBurnStatus}
  {==}

law token_burn_ok_nonmintable:
  for +total_supply: Nat
  for +max_supply: Nat
  for +burn_amt: Nat
  for htot: {Nat.is_le(burn_amt, total_supply) == True{} : Bool}
  for hmax: {Nat.is_le(burn_amt, max_supply) == True{} : Bool}
  {M.tb_status(M.token_burn(total_supply, max_supply, False{}, burn_amt)) == M.TBOk{} : M.TokenBurnStatus}

def token_burn_ok_nonmintable(total_supply, max_supply, burn_amt, htot, hmax):
  %sym_t(Nat.is_le(burn_amt, total_supply), htot) :
    {M.tb_status(M.token_burn_total_step(_, total_supply, max_supply, False{}, burn_amt)) == M.TBOk{} : M.TokenBurnStatus}
  %sym_t(Nat.is_le(burn_amt, max_supply), hmax) :
    {M.tb_status(M.token_burn_max_step(_, total_supply, Nat.sub(total_supply, burn_amt), max_supply, burn_amt)) == M.TBOk{} : M.TokenBurnStatus}
  {==}

def Laws.token_burn_no_underflow(total_supply, max_supply, is_mintable, burn_amt):
  ((hlt => token_burn_refuse_total(total_supply, max_supply, is_mintable, burn_amt, hlt)),
   ((hlt => token_burn_refuse_max(total_supply, max_supply, burn_amt, hlt)),
    ((hok => token_burn_conserve_step(M.token_burn_total_ok(total_supply, burn_amt), is_mintable, total_supply, max_supply, burn_amt, {==}, hok)),
     ((hle => token_burn_ok_mintable(total_supply, max_supply, burn_amt, hle)),
      (htot => hmax => token_burn_ok_nonmintable(total_supply, max_supply, burn_amt, htot, hmax))))))
