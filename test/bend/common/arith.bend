import Base

# Proven Peano Nat & signed Int arithmetic library for go-zenon-v1 Bend suites.
# Zero @unsafe, zero ?TODO, strict left-to-right structural termination.

# --- Logic & Discriminators ---

def absurd(-A: Type, e: Empty) -> A:
  match e:

def bool_disc(b: Bool) -> Type:
  match b:
    case True{}:
      Unit
    case False{}:
      Empty

law bool_true_ne_false:
  for e: {True{} == False{} : Bool}
  Empty

def bool_true_ne_false(e):
  %e : bool_disc(_)
  Unit{}

law bool_false_ne_true:
  for e: {False{} == True{} : Bool}
  Empty

def bool_false_ne_true(e):
  bool_true_ne_false(Equal.sym(Bool, False{}, True{}, e))

def nat_disc(n: Nat) -> Type:
  match n:
    case 0n:
      Unit
    case 1n+p:
      Empty

law nat_zero_ne_succ:
  for -p: Nat
  for  e: {0n == 1n+p : Nat}
  Empty

def nat_zero_ne_succ(p, e):
  %e : nat_disc(_)
  Unit{}

law nat_succ_ne_zero:
  for -p: Nat
  for  e: {1n+p == 0n : Nat}
  Empty

def nat_succ_ne_zero(p, e):
  nat_zero_ne_succ(p, Equal.sym(Nat, 1n+p, 0n, e))

def nat_pred(n: Nat) -> Nat:
  match n:
    case 0n:
      0n
    case 1n+p:
      p

law nat_succ_inj:
  for -a: Nat
  for -b: Nat
  for  e: {1n+a == 1n+b : Nat}
  {a == b : Nat}

def nat_succ_inj(a, b, e):
  Equal.cong(Nat, Nat, nat_pred, 1n+a, 1n+b, e)

law bool_and_intro:
  for  a: Bool
  for  b: Bool
  for ha: {a == True{} : Bool}
  for hb: {b == True{} : Bool}
  {Bool.and(a, b) == True{} : Bool}

def bool_and_intro(a, b, ha, hb):
  match a:
    case True{}:
      hb
    case False{}:
      absurd({False{} == True{} : Bool}, bool_false_ne_true(ha))

law bool_and_elim_l:
  for  a: Bool
  for  b: Bool
  for  h: {Bool.and(a, b) == True{} : Bool}
  {a == True{} : Bool}

def bool_and_elim_l(a, b, h):
  match a:
    case True{}:
      {==}
    case False{}:
      absurd({False{} == True{} : Bool}, bool_false_ne_true(h))

law bool_and_elim_r:
  for  a: Bool
  for  b: Bool
  for  h: {Bool.and(a, b) == True{} : Bool}
  {b == True{} : Bool}

def bool_and_elim_r(a, b, h):
  match a:
    case True{}:
      h
    case False{}:
      absurd({b == True{} : Bool}, bool_false_ne_true(h))

# --- Nat Addition & Subtraction ---

law add_zero_r:
  for a: Nat
  {Nat.add(a, 0n) == a : Nat}

def add_zero_r(a):
  match a:
    case 0n:
      {==}
    case 1n+p:
      %add_zero_r(p) : {1n+Nat.add(p, 0n) == 1n+_ : Nat}
      {==}

law add_succ_r:
  for a: Nat
  for b: Nat
  {Nat.add(a, 1n+b) == 1n+Nat.add(a, b) : Nat}

def add_succ_r(a, b):
  match a:
    case 0n:
      {==}
    case 1n+p:
      %add_succ_r(p, b) : {1n+Nat.add(p, 1n+b) == 1n+_ : Nat}
      {==}

law add_comm:
  for +a: Nat
  for +b: Nat
  {Nat.add(a, b) == Nat.add(b, a) : Nat}

def add_comm(a, b):
  match a:
    case 0n:
      Equal.sym(Nat, Nat.add(b, 0n), b, add_zero_r(b))
    case 1n+p:
      e1 = Equal.cong(Nat, Nat, x => 1n+x, Nat.add(p, b), Nat.add(b, p), add_comm(p, b))
      e2 = Equal.sym(Nat, Nat.add(b, 1n+p), 1n+Nat.add(b, p), add_succ_r(b, p))
      Equal.trans(Nat, 1n+Nat.add(p, b), 1n+Nat.add(b, p), Nat.add(b, 1n+p), e1, e2)

law add_assoc:
  for a: Nat
  for b: Nat
  for c: Nat
  {Nat.add(Nat.add(a, b), c) == Nat.add(a, Nat.add(b, c)) : Nat}

def add_assoc(a, b, c):
  match a:
    case 0n:
      {==}
    case 1n+p:
      %add_assoc(p, b, c) : {1n+Nat.add(Nat.add(p, b), c) == 1n+_ : Nat}
      {==}

law add_cancel_l:
  for  k: Nat
  for  a: Nat
  for  b: Nat
  for  e: {Nat.add(k, a) == Nat.add(k, b) : Nat}
  {a == b : Nat}

def add_cancel_l(k, a, b, e):
  match k:
    case 0n:
      e
    case 1n+kp:
      add_cancel_l(kp, a, b, nat_succ_inj(Nat.add(kp, a), Nat.add(kp, b), e))

law sub_zero_r:
  for a: Nat
  {Nat.sub(a, 0n) == a : Nat}

def sub_zero_r(a):
  match a:
    case 0n:
      {==}
    case 1n+p:
      {==}

law sub_self:
  for a: Nat
  {Nat.sub(a, a) == 0n : Nat}

def sub_self(a):
  match a:
    case 0n:
      {==}
    case 1n+p:
      sub_self(p)

law add_sub_cancel_l:
  for a: Nat
  for b: Nat
  {Nat.sub(Nat.add(a, b), a) == b : Nat}

def add_sub_cancel_l(a, b):
  match a:
    case 0n:
      sub_zero_r(b)
    case 1n+p:
      add_sub_cancel_l(p, b)

law add_sub_cancel_r:
  for +a: Nat
  for +b: Nat
  {Nat.sub(Nat.add(a, b), b) == a : Nat}

def add_sub_cancel_r(a, b):
  %add_comm(b, a) : {Nat.sub(_, b) == a : Nat}
  add_sub_cancel_l(b, a)

# --- Nat Multiplication ---

law mul_zero_r:
  for a: Nat
  {Nat.mul(a, 0n) == 0n : Nat}

def mul_zero_r(a):
  match a:
    case 0n:
      {==}
    case 1n+p:
      mul_zero_r(p)

law mul_one_r:
  for a: Nat
  {Nat.mul(a, 1n) == a : Nat}

def mul_one_r(a):
  match a:
    case 0n:
      {==}
    case 1n+p:
      %mul_one_r(p) : {1n+Nat.mul(p, 1n) == 1n+_ : Nat}
      {==}

law mul_succ_r:
  for +a: Nat
  for +b: Nat
  {Nat.mul(a, 1n+b) == Nat.add(a, Nat.mul(a, b)) : Nat}

def mul_succ_r(a, b):
  match a:
    case 0n:
      {==}
    case 1n+p:
      e_ih = mul_succ_r(p, b)
      e1 = Equal.cong(Nat, Nat, x => Nat.add(b, x), Nat.mul(p, 1n+b), Nat.add(p, Nat.mul(p, b)), e_ih)
      e2 = Equal.sym(Nat, Nat.add(Nat.add(b, p), Nat.mul(p, b)), Nat.add(b, Nat.add(p, Nat.mul(p, b))), add_assoc(b, p, Nat.mul(p, b)))
      e3 = Equal.cong(Nat, Nat, x => Nat.add(x, Nat.mul(p, b)), Nat.add(b, p), Nat.add(p, b), add_comm(b, p))
      e4 = add_assoc(p, b, Nat.mul(p, b))
      e12 = Equal.trans(Nat, Nat.add(b, Nat.mul(p, 1n+b)), Nat.add(b, Nat.add(p, Nat.mul(p, b))), Nat.add(Nat.add(b, p), Nat.mul(p, b)), e1, e2)
      e34 = Equal.trans(Nat, Nat.add(Nat.add(b, p), Nat.mul(p, b)), Nat.add(Nat.add(p, b), Nat.mul(p, b)), Nat.add(p, Nat.add(b, Nat.mul(p, b))), e3, e4)
      Equal.cong(Nat, Nat, x => 1n+x, Nat.add(b, Nat.mul(p, 1n+b)), Nat.add(p, Nat.add(b, Nat.mul(p, b))),
        Equal.trans(Nat, Nat.add(b, Nat.mul(p, 1n+b)), Nat.add(Nat.add(b, p), Nat.mul(p, b)), Nat.add(p, Nat.add(b, Nat.mul(p, b))), e12, e34))

law mul_comm:
  for +a: Nat
  for +b: Nat
  {Nat.mul(a, b) == Nat.mul(b, a) : Nat}

def mul_comm(a, b):
  match a:
    case 0n:
      Equal.sym(Nat, Nat.mul(b, 0n), 0n, mul_zero_r(b))
    case 1n+p:
      e1 = Equal.cong(Nat, Nat, x => Nat.add(b, x), Nat.mul(p, b), Nat.mul(b, p), mul_comm(p, b))
      e2 = Equal.sym(Nat, Nat.mul(b, 1n+p), Nat.add(b, Nat.mul(b, p)), mul_succ_r(b, p))
      Equal.trans(Nat, Nat.add(b, Nat.mul(p, b)), Nat.add(b, Nat.mul(b, p)), Nat.mul(b, 1n+p), e1, e2)

law mul_add_distr_r:
  for +a: Nat
  for +b: Nat
  for +c: Nat
  {Nat.mul(Nat.add(a, b), c) == Nat.add(Nat.mul(a, c), Nat.mul(b, c)) : Nat}

def mul_add_distr_r(a, b, c):
  match a:
    case 0n:
      {==}
    case 1n+p:
      e1 = Equal.cong(Nat, Nat, x => Nat.add(c, x), Nat.mul(Nat.add(p, b), c), Nat.add(Nat.mul(p, c), Nat.mul(b, c)), mul_add_distr_r(p, b, c))
      e2 = Equal.sym(Nat, Nat.add(Nat.add(c, Nat.mul(p, c)), Nat.mul(b, c)), Nat.add(c, Nat.add(Nat.mul(p, c), Nat.mul(b, c))), add_assoc(c, Nat.mul(p, c), Nat.mul(b, c)))
      Equal.trans(Nat, Nat.add(c, Nat.mul(Nat.add(p, b), c)), Nat.add(c, Nat.add(Nat.mul(p, c), Nat.mul(b, c))), Nat.add(Nat.add(c, Nat.mul(p, c)), Nat.mul(b, c)), e1, e2)

law mul_add_distr_l:
  for +a: Nat
  for +b: Nat
  for +c: Nat
  {Nat.mul(a, Nat.add(b, c)) == Nat.add(Nat.mul(a, b), Nat.mul(a, c)) : Nat}

def mul_add_distr_l(a, b, c):
  e1 = mul_comm(a, Nat.add(b, c))
  e2 = mul_add_distr_r(b, c, a)
  e3 = Equal.cong(Nat, Nat, x => Nat.add(x, Nat.mul(c, a)), Nat.mul(b, a), Nat.mul(a, b), mul_comm(b, a))
  e4 = Equal.cong(Nat, Nat, x => Nat.add(Nat.mul(a, b), x), Nat.mul(c, a), Nat.mul(a, c), mul_comm(c, a))
  e12 = Equal.trans(Nat, Nat.mul(a, Nat.add(b, c)), Nat.mul(Nat.add(b, c), a), Nat.add(Nat.mul(b, a), Nat.mul(c, a)), e1, e2)
  e34 = Equal.trans(Nat, Nat.add(Nat.mul(b, a), Nat.mul(c, a)), Nat.add(Nat.mul(a, b), Nat.mul(c, a)), Nat.add(Nat.mul(a, b), Nat.mul(a, c)), e3, e4)
  Equal.trans(Nat, Nat.mul(a, Nat.add(b, c)), Nat.add(Nat.mul(b, a), Nat.mul(c, a)), Nat.add(Nat.mul(a, b), Nat.mul(a, c)), e12, e34)

law mul_assoc:
  for +a: Nat
  for +b: Nat
  for +c: Nat
  {Nat.mul(Nat.mul(a, b), c) == Nat.mul(a, Nat.mul(b, c)) : Nat}

def mul_assoc(a, b, c):
  match a:
    case 0n:
      {==}
    case 1n+p:
      e1 = mul_add_distr_r(b, Nat.mul(p, b), c)
      e2 = Equal.cong(Nat, Nat, x => Nat.add(Nat.mul(b, c), x), Nat.mul(Nat.mul(p, b), c), Nat.mul(p, Nat.mul(b, c)), mul_assoc(p, b, c))
      Equal.trans(Nat, Nat.mul(Nat.add(b, Nat.mul(p, b)), c), Nat.add(Nat.mul(b, c), Nat.mul(Nat.mul(p, b), c)), Nat.add(Nat.mul(b, c), Nat.mul(p, Nat.mul(b, c))), e1, e2)

# --- Ordering & Monotonicity ---

law cmp_refl:
  for a: Nat
  {Nat.cmp(a, a) == EQ{} : Cmp}

def cmp_refl(a):
  match a:
    case 0n:
      {==}
    case 1n+p:
      cmp_refl(p)

law nat_eq_refl:
  for a: Nat
  {Nat.is_eq(a, a) == True{} : Bool}

def nat_eq_refl(a):
  Equal.cong(Cmp, Bool, Cmp.is_eq, Nat.cmp(a, a), EQ{}, cmp_refl(a))

law nat_eq_to_equal:
  for a: Nat
  for b: Nat
  for e: {Nat.is_eq(a, b) == True{} : Bool}
  {a == b : Nat}

def nat_eq_to_equal(a, b, e):
  match a b:
    case 0n 0n:
      {==}
    case 0n 1n+bp:
      absurd({0n == 1n+bp : Nat}, bool_false_ne_true(e))
    case 1n+ap 0n:
      absurd({1n+ap == 0n : Nat}, bool_false_ne_true(e))
    case 1n+ap 1n+bp:
      Equal.cong(Nat, Nat, x => 1n+x, ap, bp, nat_eq_to_equal(ap, bp, e))

law nat_le_refl:
  for a: Nat
  {Nat.is_le(a, a) == True{} : Bool}

def nat_le_refl(a):
  Equal.cong(Cmp, Bool, Cmp.is_le, Nat.cmp(a, a), EQ{}, cmp_refl(a))

law nat_le_zero:
  for a: Nat
  {Nat.is_le(0n, a) == True{} : Bool}

def nat_le_zero(a):
  match a:
    case 0n:
      {==}
    case 1n+p:
      {==}

law nat_lt_succ_self:
  for a: Nat
  {Nat.is_lt(a, 1n+a) == True{} : Bool}

def nat_lt_succ_self(a):
  match a:
    case 0n:
      {==}
    case 1n+p:
      nat_lt_succ_self(p)

law nat_lt_succ_le:
  for a: Nat
  for b: Nat
  {Nat.is_lt(a, 1n+b) == Nat.is_le(a, b) : Bool}

def nat_lt_succ_le(a, b):
  match a b:
    case 0n 0n:
      {==}
    case 0n 1n+bp:
      {==}
    case 1n 0n:
      {==}
    case 2n+app 0n:
      {==}
    case 1n+ap 1n+bp:
      nat_lt_succ_le(ap, bp)

law nat_le_add_r:
  for a: Nat
  for b: Nat
  {Nat.is_le(a, Nat.add(a, b)) == True{} : Bool}

def nat_le_add_r(a, b):
  match a:
    case 0n:
      nat_le_zero(b)
    case 1n+p:
      nat_le_add_r(p, b)

law nat_lt_add_r:
  for +a: Nat
  for +b: Nat
  {Nat.is_lt(a, 1n+Nat.add(b, a)) == True{} : Bool}

def nat_lt_add_r(a, b):
  e1 = nat_lt_succ_le(a, Nat.add(b, a))
  e2 = Equal.cong(Nat, Bool, x => Nat.is_le(a, x), Nat.add(b, a), Nat.add(a, b), add_comm(b, a))
  e3 = nat_le_add_r(a, b)
  Equal.trans(Bool, Nat.is_lt(a, 1n+Nat.add(b, a)), Nat.is_le(a, Nat.add(a, b)), True{},
    Equal.trans(Bool, Nat.is_lt(a, 1n+Nat.add(b, a)), Nat.is_le(a, Nat.add(b, a)), Nat.is_le(a, Nat.add(a, b)), e1, e2), e3)

law nat_le_trans:
  for  a: Nat
  for  b: Nat
  for  c: Nat
  for ab: {Nat.is_le(a, b) == True{} : Bool}
  for bc: {Nat.is_le(b, c) == True{} : Bool}
  {Nat.is_le(a, c) == True{} : Bool}

def nat_le_trans(a, b, c, ab, bc):
  match a b c:
    case 0n _ _:
      nat_le_zero(c)
    case 1n+ap 0n _:
      absurd({Nat.is_le(1n+ap, c) == True{} : Bool}, bool_false_ne_true(ab))
    case 1n+ap 1n+bp 0n:
      absurd({Nat.is_le(1n+ap, 0n) == True{} : Bool}, bool_false_ne_true(bc))
    case 1n+ap 1n+bp 1n+cp:
      nat_le_trans(ap, bp, cp, ab, bc)

law nat_lt_implies_le:
  for a: Nat
  for b: Nat
  for h: {Nat.is_lt(a, b) == True{} : Bool}
  {Nat.is_le(a, b) == True{} : Bool}

def nat_lt_implies_le(a, b, h):
  match a b:
    case 0n _:
      nat_le_zero(b)
    case 1n+ap 0n:
      absurd({Nat.is_le(1n+ap, 0n) == True{} : Bool}, bool_false_ne_true(h))
    case 1n+ap 1n+bp:
      nat_lt_implies_le(ap, bp, h)

law nat_lt_irrefl:
  for a: Nat
  {Nat.is_lt(a, a) == False{} : Bool}

def nat_lt_irrefl(a):
  match a:
    case 0n:
      {==}
    case 1n+p:
      nat_lt_irrefl(p)

law nat_lt_not_le:
  for  a: Nat
  for  b: Nat
  for lt: {Nat.is_lt(a, b) == True{} : Bool}
  for le: {Nat.is_le(b, a) == True{} : Bool}
  Empty

def nat_lt_not_le(a, b, lt, le):
  match a b:
    case 0n 0n:
      bool_false_ne_true(lt)
    case 0n 1n+bp:
      bool_false_ne_true(le)
    case 1n+ap 0n:
      bool_false_ne_true(lt)
    case 1n+ap 1n+bp:
      nat_lt_not_le(ap, bp, lt, le)

law nat_le_add_sub:
  for  a: Nat
  for  b: Nat
  for le: {Nat.is_le(b, a) == True{} : Bool}
  {Nat.add(b, Nat.sub(a, b)) == a : Nat}

def nat_le_add_sub(a, b, le):
  match a b:
    case 0n 0n:
      {==}
    case 0n 1n+bp:
      absurd({1n+Nat.add(bp, 0n) == 0n : Nat}, bool_false_ne_true(le))
    case 1n+ap 0n:
      {==}
    case 1n+ap 1n+bp:
      Equal.cong(Nat, Nat, x => 1n+x, Nat.add(bp, Nat.sub(ap, bp)), ap, nat_le_add_sub(ap, bp, le))

law nat_le_false_implies_lt:
  for a: Nat
  for b: Nat
  for h: {Nat.is_le(a, b) == False{} : Bool}
  {Nat.is_lt(b, a) == True{} : Bool}

def nat_le_false_implies_lt(a, b, h):
  match a b:
    case 0n 0n:
      absurd({False{} == True{} : Bool}, bool_true_ne_false(h))
    case 0n 1n+bp:
      absurd({False{} == True{} : Bool}, bool_true_ne_false(h))
    case 1n+ap 0n:
      {==}
    case 1n+ap 1n+bp:
      nat_le_false_implies_lt(ap, bp, h)

law nat_lt_false_implies_le:
  for a: Nat
  for b: Nat
  for h: {Nat.is_lt(a, b) == False{} : Bool}
  {Nat.is_le(b, a) == True{} : Bool}

def nat_lt_false_implies_le(a, b, h):
  match a b:
    case 0n 0n:
      {==}
    case 0n 1n+bp:
      absurd({Nat.is_le(1n+bp, 0n) == True{} : Bool}, bool_true_ne_false(h))
    case 1n+ap 0n:
      {==}
    case 1n+ap 1n+bp:
      nat_lt_false_implies_le(ap, bp, h)

law nat_add_le_compat_l:
  for  k: Nat
  for  a: Nat
  for  b: Nat
  for le: {Nat.is_le(a, b) == True{} : Bool}
  {Nat.is_le(Nat.add(k, a), Nat.add(k, b)) == True{} : Bool}

def nat_add_le_compat_l(k, a, b, le):
  match k:
    case 0n:
      le
    case 1n+kp:
      nat_add_le_compat_l(kp, a, b, le)

law nat_add_le_compat_r:
  for +a: Nat
  for +b: Nat
  for +k: Nat
  for le: {Nat.is_le(a, b) == True{} : Bool}
  {Nat.is_le(Nat.add(a, k), Nat.add(b, k)) == True{} : Bool}

def nat_add_le_compat_r(a, b, k, le):
  e1 = Equal.cong(Nat, Bool, x => Nat.is_le(x, Nat.add(b, k)), Nat.add(a, k), Nat.add(k, a), add_comm(a, k))
  e2 = Equal.cong(Nat, Bool, x => Nat.is_le(Nat.add(k, a), x), Nat.add(b, k), Nat.add(k, b), add_comm(b, k))
  e3 = nat_add_le_compat_l(k, a, b, le)
  Equal.trans(Bool, Nat.is_le(Nat.add(a, k), Nat.add(b, k)), Nat.is_le(Nat.add(k, a), Nat.add(k, b)), True{},
    Equal.trans(Bool, Nat.is_le(Nat.add(a, k), Nat.add(b, k)), Nat.is_le(Nat.add(k, a), Nat.add(b, k)), Nat.is_le(Nat.add(k, a), Nat.add(k, b)), e1, e2), e3)

law nat_add_le_compat:
  for +a: Nat
  for +b: Nat
  for +c: Nat
  for +d: Nat
  for ab: {Nat.is_le(a, b) == True{} : Bool}
  for cd: {Nat.is_le(c, d) == True{} : Bool}
  {Nat.is_le(Nat.add(a, c), Nat.add(b, d)) == True{} : Bool}

def nat_add_le_compat(a, b, c, d, ab, cd):
  nat_le_trans(Nat.add(a, c), Nat.add(b, c), Nat.add(b, d),
    nat_add_le_compat_r(a, b, c, ab),
    nat_add_le_compat_l(b, c, d, cd))

law nat_lt_of_add_succ_l:
  for +r: Nat
  for +x: Nat
  for +y: Nat
  for hr: {Nat.is_lt(r, 1n+x) == True{} : Bool}
  {Nat.is_lt(r, Nat.add(1n+x, y)) == True{} : Bool}

def nat_lt_of_add_succ_l(r, x, y, hr):
  e1 = nat_lt_succ_le(r, x)
  h_le = Equal.trans(Bool, Nat.is_le(r, x), Nat.is_lt(r, 1n+x), True{}, Equal.sym(Bool, Nat.is_lt(r, 1n+x), Nat.is_le(r, x), e1), hr)
  h_le2 = nat_le_trans(r, x, Nat.add(x, y), h_le, nat_le_add_r(x, y))
  Equal.trans(Bool, Nat.is_lt(r, 1n+Nat.add(x, y)), Nat.is_le(r, Nat.add(x, y)), True{}, nat_lt_succ_le(r, Nat.add(x, y)), h_le2)

# --- Euclidean Division & Modulo (Base.Nat.divmod) ---

law divmod_go_euclid:
  for +n: Nat
  for +m: Nat
  for +d: Nat
  for +r: Nat
  {Nat.add(
     Nat.mul(Pair.fst(Nat, Nat, Nat.divmod.go(n, m, d, r)), 1n+Nat.add(m, r)),
     Pair.snd(Nat, Nat, Nat.divmod.go(n, m, d, r)))
   == Nat.add(n, Nat.add(Nat.mul(d, 1n+Nat.add(m, r)), r)) : Nat}

def divmod_go_euclid(n, m, d, r):
  match n:
    case 0n:
      {==}
    case 1n+np:
      match m:
        case 0n:
          # Recursive call: Nat.divmod.go(np, r, 1n+d, 0n)
          # Divisor invariance: 1n+Nat.add(r, 0n) == 1n+r
          ih = divmod_go_euclid(np, r, 1n+d, 0n)
          lhs_eq = Equal.cong(Nat, Nat,
            div => Nat.add(Nat.mul(Pair.fst(Nat, Nat, Nat.divmod.go(np, r, 1n+d, 0n)), div),
                           Pair.snd(Nat, Nat, Nat.divmod.go(np, r, 1n+d, 0n))),
            1n+Nat.add(r, 0n), 1n+r,
            Equal.cong(Nat, Nat, x => 1n+x, Nat.add(r, 0n), r, add_zero_r(r)))
          rhs_eq = Equal.cong(Nat, Nat,
            div => Nat.add(np, Nat.add(Nat.mul(1n+d, div), 0n)),
            1n+Nat.add(r, 0n), 1n+r,
            Equal.cong(Nat, Nat, x => 1n+x, Nat.add(r, 0n), r, add_zero_r(r)))
          # From ih: lhs(1+r+0) == rhs(1+r+0) => lhs(1+r) == rhs(1+r)
          step1 = Equal.trans(Nat,
            Nat.add(Nat.mul(Pair.fst(Nat, Nat, Nat.divmod.go(np, r, 1n+d, 0n)), 1n+r),
                    Pair.snd(Nat, Nat, Nat.divmod.go(np, r, 1n+d, 0n))),
            Nat.add(Nat.mul(Pair.fst(Nat, Nat, Nat.divmod.go(np, r, 1n+d, 0n)), 1n+Nat.add(r, 0n)),
                    Pair.snd(Nat, Nat, Nat.divmod.go(np, r, 1n+d, 0n))),
            Nat.add(np, Nat.add(Nat.mul(1n+d, 1n+Nat.add(r, 0n)), 0n)),
            Equal.sym(Nat,
              Nat.add(Nat.mul(Pair.fst(Nat, Nat, Nat.divmod.go(np, r, 1n+d, 0n)), 1n+Nat.add(r, 0n)),
                      Pair.snd(Nat, Nat, Nat.divmod.go(np, r, 1n+d, 0n))),
              Nat.add(Nat.mul(Pair.fst(Nat, Nat, Nat.divmod.go(np, r, 1n+d, 0n)), 1n+r),
                      Pair.snd(Nat, Nat, Nat.divmod.go(np, r, 1n+d, 0n))),
              lhs_eq),
            ih)
          step2 = Equal.trans(Nat,
            Nat.add(Nat.mul(Pair.fst(Nat, Nat, Nat.divmod.go(np, r, 1n+d, 0n)), 1n+r),
                    Pair.snd(Nat, Nat, Nat.divmod.go(np, r, 1n+d, 0n))),
            Nat.add(np, Nat.add(Nat.mul(1n+d, 1n+Nat.add(r, 0n)), 0n)),
            Nat.add(np, Nat.add(Nat.mul(1n+d, 1n+r), 0n)),
            step1, rhs_eq)
          # Simplify rhs: np + (((1+r) + d*(1+r)) + 0) == (1+np) + (d*(1+r) + r)
          +dr = Nat.mul(d, 1n+r)
          s1 = Equal.cong(Nat, Nat, x => Nat.add(np, x), Nat.add(Nat.add(1n+r, dr), 0n), Nat.add(1n+r, dr), add_zero_r(Nat.add(1n+r, dr)))
          s2 = Equal.cong(Nat, Nat, x => Nat.add(np, x), Nat.add(1n+r, dr), 1n+Nat.add(dr, r),
                 Equal.cong(Nat, Nat, x => 1n+x, Nat.add(r, dr), Nat.add(dr, r), add_comm(r, dr)))
          s3 = add_succ_r(np, Nat.add(dr, r))
          rhs_simp = Equal.trans(Nat, Nat.add(np, Nat.add(Nat.add(1n+r, dr), 0n)), Nat.add(np, 1n+Nat.add(dr, r)), 1n+Nat.add(np, Nat.add(dr, r)),
            Equal.trans(Nat, Nat.add(np, Nat.add(Nat.add(1n+r, dr), 0n)), Nat.add(np, Nat.add(1n+r, dr)), Nat.add(np, 1n+Nat.add(dr, r)), s1, s2), s3)
          Equal.trans(Nat,
            Nat.add(Nat.mul(Pair.fst(Nat, Nat, Nat.divmod.go(np, r, 1n+d, 0n)), 1n+r),
                    Pair.snd(Nat, Nat, Nat.divmod.go(np, r, 1n+d, 0n))),
            Nat.add(np, Nat.add(Nat.mul(1n+d, 1n+r), 0n)),
            1n+Nat.add(np, Nat.add(dr, r)),
            step2, rhs_simp)
        case 1n+mp:
          # Recursive call: Nat.divmod.go(np, mp, d, 1n+r)
          # Divisor invariance: 1n+Nat.add(mp, 1n+r) == 1n+(1n+Nat.add(mp, r))
          ih = divmod_go_euclid(np, mp, d, 1n+r)
          lhs_eq = Equal.cong(Nat, Nat,
            div => Nat.add(Nat.mul(Pair.fst(Nat, Nat, Nat.divmod.go(np, mp, d, 1n+r)), div),
                           Pair.snd(Nat, Nat, Nat.divmod.go(np, mp, d, 1n+r))),
            1n+Nat.add(mp, 1n+r), 2n+Nat.add(mp, r),
            Equal.cong(Nat, Nat, x => 1n+x, Nat.add(mp, 1n+r), 1n+Nat.add(mp, r), add_succ_r(mp, r)))
          rhs_eq = Equal.cong(Nat, Nat,
            div => Nat.add(np, Nat.add(Nat.mul(d, div), 1n+r)),
            1n+Nat.add(mp, 1n+r), 2n+Nat.add(mp, r),
            Equal.cong(Nat, Nat, x => 1n+x, Nat.add(mp, 1n+r), 1n+Nat.add(mp, r), add_succ_r(mp, r)))
          step1 = Equal.trans(Nat,
            Nat.add(Nat.mul(Pair.fst(Nat, Nat, Nat.divmod.go(np, mp, d, 1n+r)), 2n+Nat.add(mp, r)),
                    Pair.snd(Nat, Nat, Nat.divmod.go(np, mp, d, 1n+r))),
            Nat.add(Nat.mul(Pair.fst(Nat, Nat, Nat.divmod.go(np, mp, d, 1n+r)), 1n+Nat.add(mp, 1n+r)),
                    Pair.snd(Nat, Nat, Nat.divmod.go(np, mp, d, 1n+r))),
            Nat.add(np, Nat.add(Nat.mul(d, 1n+Nat.add(mp, 1n+r)), 1n+r)),
            Equal.sym(Nat,
              Nat.add(Nat.mul(Pair.fst(Nat, Nat, Nat.divmod.go(np, mp, d, 1n+r)), 1n+Nat.add(mp, 1n+r)),
                      Pair.snd(Nat, Nat, Nat.divmod.go(np, mp, d, 1n+r))),
              Nat.add(Nat.mul(Pair.fst(Nat, Nat, Nat.divmod.go(np, mp, d, 1n+r)), 2n+Nat.add(mp, r)),
                      Pair.snd(Nat, Nat, Nat.divmod.go(np, mp, d, 1n+r))),
              lhs_eq),
            ih)
          step2 = Equal.trans(Nat,
            Nat.add(Nat.mul(Pair.fst(Nat, Nat, Nat.divmod.go(np, mp, d, 1n+r)), 2n+Nat.add(mp, r)),
                    Pair.snd(Nat, Nat, Nat.divmod.go(np, mp, d, 1n+r))),
            Nat.add(np, Nat.add(Nat.mul(d, 1n+Nat.add(mp, 1n+r)), 1n+r)),
            Nat.add(np, Nat.add(Nat.mul(d, 2n+Nat.add(mp, r)), 1n+r)),
            step1, rhs_eq)
          +dm = Nat.mul(d, 2n+Nat.add(mp, r))
          r1 = Equal.cong(Nat, Nat, x => Nat.add(np, x), Nat.add(dm, 1n+r), 1n+Nat.add(dm, r), add_succ_r(dm, r))
          r2 = add_succ_r(np, Nat.add(dm, r))
          rhs_simp = Equal.trans(Nat, Nat.add(np, Nat.add(dm, 1n+r)), Nat.add(np, 1n+Nat.add(dm, r)), 1n+Nat.add(np, Nat.add(dm, r)), r1, r2)
          Equal.trans(Nat,
            Nat.add(Nat.mul(Pair.fst(Nat, Nat, Nat.divmod.go(np, mp, d, 1n+r)), 2n+Nat.add(mp, r)),
                    Pair.snd(Nat, Nat, Nat.divmod.go(np, mp, d, 1n+r))),
            Nat.add(np, Nat.add(dm, 1n+r)),
            1n+Nat.add(np, Nat.add(dm, r)),
            step2, rhs_simp)

law divmod_go_rem_lt:
  for +n: Nat
  for +m: Nat
  for +d: Nat
  for +r: Nat
  {Nat.is_lt(Pair.snd(Nat, Nat, Nat.divmod.go(n, m, d, r)), 1n+Nat.add(m, r)) == True{} : Bool}

def divmod_go_rem_lt(n, m, d, r):
  match n:
    case 0n:
      nat_lt_add_r(r, m)
    case 1n+np:
      match m:
        case 0n:
          ih = divmod_go_rem_lt(np, r, 1n+d, 0n)
          e_div = Equal.cong(Nat, Nat, x => 1n+x, Nat.add(r, 0n), r, add_zero_r(r))
          e_lt = Equal.cong(Nat, Bool, div => Nat.is_lt(Pair.snd(Nat, Nat, Nat.divmod.go(np, r, 1n+d, 0n)), div), 1n+Nat.add(r, 0n), 1n+r, e_div)
          Equal.trans(Bool,
            Nat.is_lt(Pair.snd(Nat, Nat, Nat.divmod.go(np, r, 1n+d, 0n)), 1n+r),
            Nat.is_lt(Pair.snd(Nat, Nat, Nat.divmod.go(np, r, 1n+d, 0n)), 1n+Nat.add(r, 0n)),
            True{},
            Equal.sym(Bool,
              Nat.is_lt(Pair.snd(Nat, Nat, Nat.divmod.go(np, r, 1n+d, 0n)), 1n+Nat.add(r, 0n)),
              Nat.is_lt(Pair.snd(Nat, Nat, Nat.divmod.go(np, r, 1n+d, 0n)), 1n+r),
              e_lt),
            ih)
        case 1n+mp:
          ih = divmod_go_rem_lt(np, mp, d, 1n+r)
          e_div = Equal.cong(Nat, Nat, x => 1n+x, Nat.add(mp, 1n+r), 1n+Nat.add(mp, r), add_succ_r(mp, r))
          e_lt = Equal.cong(Nat, Bool, div => Nat.is_lt(Pair.snd(Nat, Nat, Nat.divmod.go(np, mp, d, 1n+r)), div), 1n+Nat.add(mp, 1n+r), 2n+Nat.add(mp, r), e_div)
          Equal.trans(Bool,
            Nat.is_lt(Pair.snd(Nat, Nat, Nat.divmod.go(np, mp, d, 1n+r)), 2n+Nat.add(mp, r)),
            Nat.is_lt(Pair.snd(Nat, Nat, Nat.divmod.go(np, mp, d, 1n+r)), 1n+Nat.add(mp, 1n+r)),
            True{},
            Equal.sym(Bool,
              Nat.is_lt(Pair.snd(Nat, Nat, Nat.divmod.go(np, mp, d, 1n+r)), 1n+Nat.add(mp, 1n+r)),
              Nat.is_lt(Pair.snd(Nat, Nat, Nat.divmod.go(np, mp, d, 1n+r)), 2n+Nat.add(mp, r)),
              e_lt),
            ih)

law divmod_euclid:
  for +a: Nat
  for +bp: Nat
  {Nat.add(Nat.mul(Nat.div(a, 1n+bp), 1n+bp), Nat.mod(a, 1n+bp)) == a : Nat}

def divmod_euclid(a, bp):
  h = divmod_go_euclid(a, bp, 0n, 0n)
  e_div = Equal.cong(Nat, Nat, x => 1n+x, Nat.add(bp, 0n), bp, add_zero_r(bp))
  lhs_eq = Equal.cong(Nat, Nat,
    div => Nat.add(Nat.mul(Pair.fst(Nat, Nat, Nat.divmod.go(a, bp, 0n, 0n)), div),
                   Pair.snd(Nat, Nat, Nat.divmod.go(a, bp, 0n, 0n))),
    1n+Nat.add(bp, 0n), 1n+bp, e_div)
  step1 = Equal.trans(Nat,
    Nat.add(Nat.mul(Pair.fst(Nat, Nat, Nat.divmod.go(a, bp, 0n, 0n)), 1n+bp),
            Pair.snd(Nat, Nat, Nat.divmod.go(a, bp, 0n, 0n))),
    Nat.add(Nat.mul(Pair.fst(Nat, Nat, Nat.divmod.go(a, bp, 0n, 0n)), 1n+Nat.add(bp, 0n)),
            Pair.snd(Nat, Nat, Nat.divmod.go(a, bp, 0n, 0n))),
    Nat.add(a, 0n),
    Equal.sym(Nat,
      Nat.add(Nat.mul(Pair.fst(Nat, Nat, Nat.divmod.go(a, bp, 0n, 0n)), 1n+Nat.add(bp, 0n)),
              Pair.snd(Nat, Nat, Nat.divmod.go(a, bp, 0n, 0n))),
      Nat.add(Nat.mul(Pair.fst(Nat, Nat, Nat.divmod.go(a, bp, 0n, 0n)), 1n+bp),
              Pair.snd(Nat, Nat, Nat.divmod.go(a, bp, 0n, 0n))),
      lhs_eq),
    h)
  Equal.trans(Nat,
    Nat.add(Nat.mul(Nat.div(a, 1n+bp), 1n+bp), Nat.mod(a, 1n+bp)),
    Nat.add(a, 0n), a, step1, add_zero_r(a))

law divmod_rem_lt:
  for +a: Nat
  for +bp: Nat
  {Nat.is_lt(Nat.mod(a, 1n+bp), 1n+bp) == True{} : Bool}

def divmod_rem_lt(a, bp):
  h = divmod_go_rem_lt(a, bp, 0n, 0n)
  e_div = Equal.cong(Nat, Nat, x => 1n+x, Nat.add(bp, 0n), bp, add_zero_r(bp))
  e_lt = Equal.cong(Nat, Bool, div => Nat.is_lt(Pair.snd(Nat, Nat, Nat.divmod.go(a, bp, 0n, 0n)), div), 1n+Nat.add(bp, 0n), 1n+bp, e_div)
  Equal.trans(Bool,
    Nat.is_lt(Nat.mod(a, 1n+bp), 1n+bp),
    Nat.is_lt(Nat.mod(a, 1n+bp), 1n+Nat.add(bp, 0n)),
    True{},
    Equal.sym(Bool,
      Nat.is_lt(Nat.mod(a, 1n+bp), 1n+Nat.add(bp, 0n)),
      Nat.is_lt(Nat.mod(a, 1n+bp), 1n+bp),
      e_lt),
    h)

# Uniqueness of Euclidean quotient & remainder

law euclid_not_zero_succ:
  for +r1: Nat
  for +q2p: Nat
  for +r2: Nat
  for +bp: Nat
  for eq: {r1 == Nat.add(Nat.mul(1n+q2p, 1n+bp), r2) : Nat}
  for h1: {Nat.is_lt(r1, 1n+bp) == True{} : Bool}
  Empty

def euclid_not_zero_succ(r1, q2p, r2, bp, eq, h1):
  # r1 = (1+bp) + (q2p*(1+bp) + r2), so (1+bp) <= r1, contradicting r1 < 1+bp
  e_rhs = add_assoc(1n+bp, Nat.mul(q2p, 1n+bp), r2)
  eq2 = Equal.trans(Nat, r1, Nat.add(Nat.add(1n+bp, Nat.mul(q2p, 1n+bp)), r2), Nat.add(1n+bp, Nat.add(Nat.mul(q2p, 1n+bp), r2)), eq, e_rhs)
  h_le_rhs = nat_le_add_r(1n+bp, Nat.add(Nat.mul(q2p, 1n+bp), r2))
  h_le = Equal.trans(Bool,
    Nat.is_le(1n+bp, r1),
    Nat.is_le(1n+bp, Nat.add(1n+bp, Nat.add(Nat.mul(q2p, 1n+bp), r2))),
    True{},
    Equal.cong(Nat, Bool, x => Nat.is_le(1n+bp, x), r1, Nat.add(1n+bp, Nat.add(Nat.mul(q2p, 1n+bp), r2)), eq2),
    h_le_rhs)
  nat_lt_not_le(r1, 1n+bp, h1, h_le)

law divmod_unique_q:
  for +q1: Nat
  for +r1: Nat
  for +q2: Nat
  for +r2: Nat
  for +bp: Nat
  for eq: {Nat.add(Nat.mul(q1, 1n+bp), r1) == Nat.add(Nat.mul(q2, 1n+bp), r2) : Nat}
  for h1: {Nat.is_lt(r1, 1n+bp) == True{} : Bool}
  for h2: {Nat.is_lt(r2, 1n+bp) == True{} : Bool}
  {q1 == q2 : Nat}

def divmod_unique_q(q1, r1, q2, r2, bp, eq, h1, h2):
  match q1 q2:
    case 0n 0n:
      {==}
    case 0n 1n+q2p:
      absurd({0n == 1n+q2p : Nat}, euclid_not_zero_succ(r1, q2p, r2, bp, eq, h1))
    case 1n+q1p 0n:
      absurd({1n+q1p == 0n : Nat}, euclid_not_zero_succ(r2, q1p, r1, bp,
        Equal.sym(Nat, Nat.add(Nat.mul(1n+q1p, 1n+bp), r1), r2, eq), h2))
    case 1n+q1p 1n+q2p:
      e_l = add_assoc(1n+bp, Nat.mul(q1p, 1n+bp), r1)
      e_r = add_assoc(1n+bp, Nat.mul(q2p, 1n+bp), r2)
      e_mid = Equal.trans(Nat,
        Nat.add(1n+bp, Nat.add(Nat.mul(q1p, 1n+bp), r1)),
        Nat.add(Nat.add(1n+bp, Nat.mul(q1p, 1n+bp)), r1),
        Nat.add(Nat.add(1n+bp, Nat.mul(q2p, 1n+bp)), r2),
        Equal.sym(Nat, Nat.add(Nat.add(1n+bp, Nat.mul(q1p, 1n+bp)), r1), Nat.add(1n+bp, Nat.add(Nat.mul(q1p, 1n+bp), r1)), e_l),
        eq)
      e_both = Equal.trans(Nat,
        Nat.add(1n+bp, Nat.add(Nat.mul(q1p, 1n+bp), r1)),
        Nat.add(Nat.add(1n+bp, Nat.mul(q2p, 1n+bp)), r2),
        Nat.add(1n+bp, Nat.add(Nat.mul(q2p, 1n+bp), r2)),
        e_mid, e_r)
      e_sub = add_cancel_l(1n+bp, Nat.add(Nat.mul(q1p, 1n+bp), r1), Nat.add(Nat.mul(q2p, 1n+bp), r2), e_both)
      Equal.cong(Nat, Nat, x => 1n+x, q1p, q2p, divmod_unique_q(q1p, r1, q2p, r2, bp, e_sub, h1, h2))

law divmod_unique_r:
  for +q1: Nat
  for +r1: Nat
  for +q2: Nat
  for +r2: Nat
  for +bp: Nat
  for eq: {Nat.add(Nat.mul(q1, 1n+bp), r1) == Nat.add(Nat.mul(q2, 1n+bp), r2) : Nat}
  for h1: {Nat.is_lt(r1, 1n+bp) == True{} : Bool}
  for h2: {Nat.is_lt(r2, 1n+bp) == True{} : Bool}
  {r1 == r2 : Nat}

def divmod_unique_r(q1, r1, q2, r2, bp, eq, h1, h2):
  match q1 q2:
    case 0n 0n:
      eq
    case 0n 1n+q2p:
      absurd({r1 == r2 : Nat}, euclid_not_zero_succ(r1, q2p, r2, bp, eq, h1))
    case 1n+q1p 0n:
      absurd({r1 == r2 : Nat}, euclid_not_zero_succ(r2, q1p, r1, bp,
        Equal.sym(Nat, Nat.add(Nat.mul(1n+q1p, 1n+bp), r1), r2, eq), h2))
    case 1n+q1p 1n+q2p:
      e_l = add_assoc(1n+bp, Nat.mul(q1p, 1n+bp), r1)
      e_r = add_assoc(1n+bp, Nat.mul(q2p, 1n+bp), r2)
      e_mid = Equal.trans(Nat,
        Nat.add(1n+bp, Nat.add(Nat.mul(q1p, 1n+bp), r1)),
        Nat.add(Nat.add(1n+bp, Nat.mul(q1p, 1n+bp)), r1),
        Nat.add(Nat.add(1n+bp, Nat.mul(q2p, 1n+bp)), r2),
        Equal.sym(Nat, Nat.add(Nat.add(1n+bp, Nat.mul(q1p, 1n+bp)), r1), Nat.add(1n+bp, Nat.add(Nat.mul(q1p, 1n+bp), r1)), e_l),
        eq)
      e_both = Equal.trans(Nat,
        Nat.add(1n+bp, Nat.add(Nat.mul(q1p, 1n+bp), r1)),
        Nat.add(Nat.add(1n+bp, Nat.mul(q2p, 1n+bp)), r2),
        Nat.add(1n+bp, Nat.add(Nat.mul(q2p, 1n+bp), r2)),
        e_mid, e_r)
      e_sub = add_cancel_l(1n+bp, Nat.add(Nat.mul(q1p, 1n+bp), r1), Nat.add(Nat.mul(q2p, 1n+bp), r2), e_both)
      divmod_unique_r(q1p, r1, q2p, r2, bp, e_sub, h1, h2)

law div_add_mul:
  for +q: Nat
  for +r: Nat
  for +bp: Nat
  for hr: {Nat.is_lt(r, 1n+bp) == True{} : Bool}
  {Nat.div(Nat.add(Nat.mul(q, 1n+bp), r), 1n+bp) == q : Nat}

def div_add_mul(q, r, bp, hr):
  +a = Nat.add(Nat.mul(q, 1n+bp), r)
  divmod_unique_q(Nat.div(a, 1n+bp), Nat.mod(a, 1n+bp), q, r, bp, divmod_euclid(a, bp), divmod_rem_lt(a, bp), hr)

law mod_add_mul:
  for +q: Nat
  for +r: Nat
  for +bp: Nat
  for hr: {Nat.is_lt(r, 1n+bp) == True{} : Bool}
  {Nat.mod(Nat.add(Nat.mul(q, 1n+bp), r), 1n+bp) == r : Nat}

def mod_add_mul(q, r, bp, hr):
  +a = Nat.add(Nat.mul(q, 1n+bp), r)
  divmod_unique_r(Nat.div(a, 1n+bp), Nat.mod(a, 1n+bp), q, r, bp, divmod_euclid(a, bp), divmod_rem_lt(a, bp), hr)

law div_small:
  for +r: Nat
  for +bp: Nat
  for hr: {Nat.is_lt(r, 1n+bp) == True{} : Bool}
  {Nat.div(r, 1n+bp) == 0n : Nat}

def div_small(r, bp, hr):
  div_add_mul(0n, r, bp, hr)

law mod_small:
  for +r: Nat
  for +bp: Nat
  for hr: {Nat.is_lt(r, 1n+bp) == True{} : Bool}
  {Nat.mod(r, 1n+bp) == r : Nat}

def mod_small(r, bp, hr):
  mod_add_mul(0n, r, bp, hr)

# --- Ceiling Division & Signed Int (TruncDiv vs FloorDiv) ---

def ceil_div(a: Nat, +b: Nat) -> Nat:
  match b:
    case 0n:
      0n
    case 1n+bp:
      Nat.div(Nat.add(a, bp), 1n+bp)

law ceil_div_divisible:
  for +a: Nat
  for +bp: Nat
  for hr: {Nat.mod(a, 1n+bp) == 0n : Nat}
  {ceil_div(a, 1n+bp) == Nat.div(a, 1n+bp) : Nat}

def ceil_div_divisible(a, bp, hr):
  +q = Nat.div(a, 1n+bp)
  e_a = Equal.trans(Nat,
    Nat.mul(q, 1n+bp),
    Nat.add(Nat.mul(q, 1n+bp), 0n),
    a,
    Equal.sym(Nat, Nat.add(Nat.mul(q, 1n+bp), 0n), Nat.mul(q, 1n+bp), add_zero_r(Nat.mul(q, 1n+bp))),
    Equal.trans(Nat,
      Nat.add(Nat.mul(q, 1n+bp), 0n),
      Nat.add(Nat.mul(q, 1n+bp), Nat.mod(a, 1n+bp)),
      a,
      Equal.cong(Nat, Nat, x => Nat.add(Nat.mul(q, 1n+bp), x), 0n, Nat.mod(a, 1n+bp), Equal.sym(Nat, Nat.mod(a, 1n+bp), 0n, hr)),
      divmod_euclid(a, bp)))
  e_arg = Equal.cong(Nat, Nat, x => Nat.add(x, bp), a, Nat.mul(q, 1n+bp), Equal.sym(Nat, Nat.mul(q, 1n+bp), a, e_a))
  Equal.trans(Nat,
    Nat.div(Nat.add(a, bp), 1n+bp),
    Nat.div(Nat.add(Nat.mul(q, 1n+bp), bp), 1n+bp),
    q,
    Equal.cong(Nat, Nat, x => Nat.div(x, 1n+bp), Nat.add(a, bp), Nat.add(Nat.mul(q, 1n+bp), bp), e_arg),
    div_add_mul(q, bp, bp, nat_lt_succ_self(bp)))

law ceil_div_indivisible_core:
  for +q: Nat
  for +bp: Nat
  for +rp: Nat
  for h_1rp_lt: {Nat.is_lt(1n+rp, 1n+bp) == True{} : Bool}
  {Nat.div(Nat.add(Nat.add(Nat.mul(q, 1n+bp), 1n+rp), bp), 1n+bp) == 1n+q : Nat}

def ceil_div_indivisible_core(q, bp, rp, h_1rp_lt):
  h_rp_le = nat_lt_implies_le(rp, bp, h_1rp_lt)
  h_rp_lt = Equal.trans(Bool, Nat.is_lt(rp, 1n+bp), Nat.is_le(rp, bp), True{}, nat_lt_succ_le(rp, bp), h_rp_le)
  +qb = Nat.mul(q, 1n+bp)
  s2 = add_assoc(qb, 1n+rp, bp)
  s3 = Equal.cong(Nat, Nat, x => Nat.add(qb, 1n+x), Nat.add(rp, bp), Nat.add(bp, rp), add_comm(rp, bp))
  s4 = Equal.sym(Nat, Nat.add(Nat.add(qb, 1n+bp), rp), Nat.add(qb, Nat.add(1n+bp, rp)), add_assoc(qb, 1n+bp, rp))
  s5 = Equal.cong(Nat, Nat, x => Nat.add(x, rp), Nat.add(qb, 1n+bp), Nat.add(1n+bp, qb), add_comm(qb, 1n+bp))
  s23 = Equal.trans(Nat, Nat.add(Nat.add(qb, 1n+rp), bp), Nat.add(qb, Nat.add(1n+rp, bp)), Nat.add(qb, Nat.add(1n+bp, rp)), s2, s3)
  s234 = Equal.trans(Nat, Nat.add(Nat.add(qb, 1n+rp), bp), Nat.add(qb, Nat.add(1n+bp, rp)), Nat.add(Nat.add(qb, 1n+bp), rp), s23, s4)
  e_arg = Equal.trans(Nat, Nat.add(Nat.add(qb, 1n+rp), bp), Nat.add(Nat.add(qb, 1n+bp), rp), Nat.add(Nat.mul(1n+q, 1n+bp), rp), s234, s5)
  Equal.trans(Nat,
    Nat.div(Nat.add(Nat.add(qb, 1n+rp), bp), 1n+bp),
    Nat.div(Nat.add(Nat.mul(1n+q, 1n+bp), rp), 1n+bp),
    1n+q,
    Equal.cong(Nat, Nat, x => Nat.div(x, 1n+bp), Nat.add(Nat.add(qb, 1n+rp), bp), Nat.add(Nat.mul(1n+q, 1n+bp), rp), e_arg),
    div_add_mul(1n+q, rp, bp, h_rp_lt))

law ceil_div_indivisible_go:
  for +q: Nat
  for +r: Nat
  for +bp: Nat
  for +rp: Nat
  for hr: {r == 1n+rp : Nat}
  {Nat.is_lt(r, 1n+bp) == True{} : Bool} ->
  {Nat.div(Nat.add(Nat.add(Nat.mul(q, 1n+bp), r), bp), 1n+bp) == 1n+q : Nat}

def ceil_div_indivisible_go(q, r, bp, rp, hr):
  %Equal.sym(Nat, r, 1n+rp, hr) : {Nat.is_lt(_, 1n+bp) == True{} : Bool} -> {Nat.div(Nat.add(Nat.add(Nat.mul(q, 1n+bp), _), bp), 1n+bp) == 1n+q : Nat}
  h_lt => ceil_div_indivisible_core(q, bp, rp, h_lt)

law ceil_div_indivisible:
  for +a: Nat
  for +bp: Nat
  for +rp: Nat
  for hr: {Nat.mod(a, 1n+bp) == 1n+rp : Nat}
  {ceil_div(a, 1n+bp) == 1n+Nat.div(a, 1n+bp) : Nat}

def ceil_div_indivisible(a, bp, rp, hr):
  +q = Nat.div(a, 1n+bp)
  +r = Nat.mod(a, 1n+bp)
  e_a = Equal.sym(Nat, Nat.add(Nat.mul(q, 1n+bp), r), a, divmod_euclid(a, bp))
  e1 = Equal.cong(Nat, Nat, x => Nat.div(Nat.add(x, bp), 1n+bp), a, Nat.add(Nat.mul(q, 1n+bp), r), e_a)
  e2 = ceil_div_indivisible_go(q, r, bp, rp, hr, divmod_rem_lt(a, bp))
  Equal.trans(Nat, Nat.div(Nat.add(a, bp), 1n+bp), Nat.div(Nat.add(Nat.add(Nat.mul(q, 1n+bp), r), bp), 1n+bp), 1n+q, e1, e2)

# Signed integer with canonical unique zero (Pos{0n}) and negative -(1+pred)
type Int is Data:
  Pos{mag: Nat}
  Neg{pred: Nat}

def Int.neg_of_nat(n: Nat) -> Int:
  match n:
    case 0n:
      Pos{0n}
    case 1n+p:
      Neg{p}

def Int.pred(x: Int) -> Int:
  match x:
    case Pos{0n}:
      Neg{0n}
    case Pos{1n+p}:
      Pos{p}
    case Neg{p}:
      Neg{1n+p}

def Int.succ(x: Int) -> Int:
  match x:
    case Pos{m}:
      Pos{1n+m}
    case Neg{0n}:
      Pos{0n}
    case Neg{1n+p}:
      Neg{p}

def Int.is_eq(a: Int, b: Int) -> Bool:
  match a b:
    case Pos{x} Pos{y}:
      Nat.is_eq(x, y)
    case Neg{x} Neg{y}:
      Nat.is_eq(x, y)
    case _ _:
      False{}

def Int.show(x: Int) -> String:
  match x:
    case Pos{m}:
      Nat.show(m)
    case Neg{p}:
      "-" ++ Nat.show(1n+p)

# Truncated division toward 0 (Go big.Int.Quo)
def Int.trunc_div(a: Int, b: Nat) -> Int:
  match a:
    case Pos{m}:
      Pos{Nat.div(m, b)}
    case Neg{p}:
      Int.neg_of_nat(Nat.div(1n+p, b))

# Euclidean floor division toward -infinity for b > 0 (Go big.Int.Div)
def Int.floor_div(a: Int, b: Nat) -> Int:
  match a:
    case Pos{m}:
      Pos{Nat.div(m, b)}
    case Neg{p}:
      Int.neg_of_nat(ceil_div(1n+p, b))

law int_pred_neg_of_nat:
  for n: Nat
  {Int.neg_of_nat(1n+n) == Int.pred(Int.neg_of_nat(n)) : Int}

def int_pred_neg_of_nat(n):
  match n:
    case 0n:
      {==}
    case 1n+p:
      {==}

law floor_vs_trunc_neg_divisible:
  for +p: Nat
  for +bp: Nat
  for hr: {Nat.mod(1n+p, 1n+bp) == 0n : Nat}
  {Int.floor_div(Neg{p}, 1n+bp) == Int.trunc_div(Neg{p}, 1n+bp) : Int}

def floor_vs_trunc_neg_divisible(p, bp, hr):
  Equal.cong(Nat, Int, Int.neg_of_nat, ceil_div(1n+p, 1n+bp), Nat.div(1n+p, 1n+bp),
    ceil_div_divisible(1n+p, bp, hr))

law floor_vs_trunc_neg_indivisible:
  for +p: Nat
  for +bp: Nat
  for +rp: Nat
  for hr: {Nat.mod(1n+p, 1n+bp) == 1n+rp : Nat}
  {Int.floor_div(Neg{p}, 1n+bp) == Int.pred(Int.trunc_div(Neg{p}, 1n+bp)) : Int}

def floor_vs_trunc_neg_indivisible(p, bp, rp, hr):
  e1 = Equal.cong(Nat, Int, Int.neg_of_nat, ceil_div(1n+p, 1n+bp), 1n+Nat.div(1n+p, 1n+bp),
         ceil_div_indivisible(1n+p, bp, rp, hr))
  e2 = int_pred_neg_of_nat(Nat.div(1n+p, 1n+bp))
  Equal.trans(Int, Int.neg_of_nat(ceil_div(1n+p, 1n+bp)), Int.neg_of_nat(1n+Nat.div(1n+p, 1n+bp)), Int.pred(Int.neg_of_nat(Nat.div(1n+p, 1n+bp))), e1, e2)

# --- Additional Reusable Bounds, Multiplication & Division Lemmas ---

law nat_add_le_cancel_l:
  for  k: Nat
  for  a: Nat
  for  b: Nat
  for le: {Nat.is_le(Nat.add(k, a), Nat.add(k, b)) == True{} : Bool}
  {Nat.is_le(a, b) == True{} : Bool}

def nat_add_le_cancel_l(k, a, b, le):
  match k:
    case 0n:
      le
    case 1n+kp:
      nat_add_le_cancel_l(kp, a, b, le)

law nat_add_le_cancel_r:
  for +a: Nat
  for +b: Nat
  for +k: Nat
  for le: {Nat.is_le(Nat.add(a, k), Nat.add(b, k)) == True{} : Bool}
  {Nat.is_le(a, b) == True{} : Bool}

def nat_add_le_cancel_r(a, b, k, le):
  e1 = Equal.cong(Nat, Bool, x => Nat.is_le(x, Nat.add(b, k)), Nat.add(k, a), Nat.add(a, k), add_comm(k, a))
  e2 = Equal.cong(Nat, Bool, x => Nat.is_le(Nat.add(k, a), x), Nat.add(k, b), Nat.add(b, k), add_comm(k, b))
  h1 = Equal.trans(Bool, Nat.is_le(Nat.add(k, a), Nat.add(b, k)), Nat.is_le(Nat.add(a, k), Nat.add(b, k)), True{}, e1, le)
  h2 = Equal.trans(Bool, Nat.is_le(Nat.add(k, a), Nat.add(k, b)), Nat.is_le(Nat.add(k, a), Nat.add(b, k)), True{}, e2, h1)
  nat_add_le_cancel_l(k, a, b, h2)

law nat_lt_trans_le:
  for  a: Nat
  for  b: Nat
  for  c: Nat
  for ab: {Nat.is_lt(a, b) == True{} : Bool}
  for bc: {Nat.is_le(b, c) == True{} : Bool}
  {Nat.is_lt(a, c) == True{} : Bool}

def nat_lt_trans_le(a, b, c, ab, bc):
  match a b c:
    case 0n 0n _:
      absurd({Nat.is_lt(0n, c) == True{} : Bool}, bool_false_ne_true(ab))
    case 0n 1n+bp 0n:
      absurd({False{} == True{} : Bool}, bool_false_ne_true(bc))
    case 0n 1n+bp 1n+cp:
      {==}
    case 1n+ap 0n _:
      absurd({Nat.is_lt(1n+ap, c) == True{} : Bool}, bool_false_ne_true(ab))
    case 1n+ap 1n+bp 0n:
      absurd({False{} == True{} : Bool}, bool_false_ne_true(bc))
    case 1n+ap 1n+bp 1n+cp:
      nat_lt_trans_le(ap, bp, cp, ab, bc)

law nat_le_trans_lt:
  for  a: Nat
  for  b: Nat
  for  c: Nat
  for ab: {Nat.is_le(a, b) == True{} : Bool}
  for bc: {Nat.is_lt(b, c) == True{} : Bool}
  {Nat.is_lt(a, c) == True{} : Bool}

def nat_le_trans_lt(a, b, c, ab, bc):
  match a b c:
    case 0n 0n 0n:
      absurd({False{} == True{} : Bool}, bool_false_ne_true(bc))
    case 0n 1n+bp 0n:
      absurd({False{} == True{} : Bool}, bool_false_ne_true(bc))
    case 0n _ 1n+cp:
      {==}
    case 1n+ap 0n _:
      absurd({Nat.is_lt(1n+ap, c) == True{} : Bool}, bool_false_ne_true(ab))
    case 1n+ap 1n+bp 0n:
      absurd({False{} == True{} : Bool}, bool_false_ne_true(bc))
    case 1n+ap 1n+bp 1n+cp:
      nat_le_trans_lt(ap, bp, cp, ab, bc)

law nat_lt_to_succ_le:
  for a: Nat
  for b: Nat
  {Nat.is_lt(a, b) == Nat.is_le(1n+a, b) : Bool}

def nat_lt_to_succ_le(a, b):
  match a b:
    case 0n 0n:
      {==}
    case 0n 1n+bp:
      Equal.sym(Bool, Nat.is_le(0n, bp), True{}, nat_le_zero(bp))
    case 1n+ap 0n:
      {==}
    case 1n+ap 1n+bp:
      nat_lt_to_succ_le(ap, bp)

law nat_mul_le_compat_l:
  for +k: Nat
  for +a: Nat
  for +b: Nat
  for le: {Nat.is_le(a, b) == True{} : Bool}
  {Nat.is_le(Nat.mul(k, a), Nat.mul(k, b)) == True{} : Bool}

def nat_mul_le_compat_l(k, a, b, le):
  +d = Nat.sub(b, a)
  e_b = nat_le_add_sub(b, a, le)
  e1 = Equal.cong(Nat, Bool, x => Nat.is_le(Nat.mul(k, a), Nat.mul(k, x)), b, Nat.add(a, d), Equal.sym(Nat, Nat.add(a, d), b, e_b))
  e2 = Equal.cong(Nat, Bool, x => Nat.is_le(Nat.mul(k, a), x), Nat.mul(k, Nat.add(a, d)), Nat.add(Nat.mul(k, a), Nat.mul(k, d)), mul_add_distr_l(k, a, d))
  Equal.trans(Bool, Nat.is_le(Nat.mul(k, a), Nat.mul(k, b)), Nat.is_le(Nat.mul(k, a), Nat.add(Nat.mul(k, a), Nat.mul(k, d))), True{},
    Equal.trans(Bool, Nat.is_le(Nat.mul(k, a), Nat.mul(k, b)), Nat.is_le(Nat.mul(k, a), Nat.mul(k, Nat.add(a, d))), Nat.is_le(Nat.mul(k, a), Nat.add(Nat.mul(k, a), Nat.mul(k, d))), e1, e2),
    nat_le_add_r(Nat.mul(k, a), Nat.mul(k, d)))

law nat_mul_le_compat_r:
  for +a: Nat
  for +b: Nat
  for +k: Nat
  for le: {Nat.is_le(a, b) == True{} : Bool}
  {Nat.is_le(Nat.mul(a, k), Nat.mul(b, k)) == True{} : Bool}

def nat_mul_le_compat_r(a, b, k, le):
  e1 = Equal.cong(Nat, Bool, x => Nat.is_le(x, Nat.mul(b, k)), Nat.mul(a, k), Nat.mul(k, a), mul_comm(a, k))
  e2 = Equal.cong(Nat, Bool, x => Nat.is_le(Nat.mul(k, a), x), Nat.mul(b, k), Nat.mul(k, b), mul_comm(b, k))
  Equal.trans(Bool, Nat.is_le(Nat.mul(a, k), Nat.mul(b, k)), Nat.is_le(Nat.mul(k, a), Nat.mul(k, b)), True{},
    Equal.trans(Bool, Nat.is_le(Nat.mul(a, k), Nat.mul(b, k)), Nat.is_le(Nat.mul(k, a), Nat.mul(b, k)), Nat.is_le(Nat.mul(k, a), Nat.mul(k, b)), e1, e2),
    nat_mul_le_compat_l(k, a, b, le))

law nat_sub_le_of_le_add:
  for +s: Nat
  for +x: Nat
  for +k: Nat
  for h1: {Nat.is_le(k, s) == True{} : Bool}
  for h2: {Nat.is_le(s, Nat.add(x, k)) == True{} : Bool}
  {Nat.is_le(Nat.sub(s, k), x) == True{} : Bool}

def nat_sub_le_of_le_add(s, x, k, h1, h2):
  e_s = nat_le_add_sub(s, k, h1)
  h_sum = Equal.trans(Bool,
    Nat.is_le(Nat.add(k, Nat.sub(s, k)), Nat.add(k, x)),
    Nat.is_le(s, Nat.add(k, x)),
    True{},
    Equal.cong(Nat, Bool, v => Nat.is_le(v, Nat.add(k, x)), Nat.add(k, Nat.sub(s, k)), s, e_s),
    Equal.trans(Bool,
      Nat.is_le(s, Nat.add(k, x)),
      Nat.is_le(s, Nat.add(x, k)),
      True{},
      Equal.cong(Nat, Bool, v => Nat.is_le(s, v), Nat.add(k, x), Nat.add(x, k), add_comm(k, x)),
      h2))
  nat_add_le_cancel_l(k, Nat.sub(s, k), x, h_sum)

law nat_le_sub_of_add_le:
  for +a: Nat
  for +b: Nat
  for +c: Nat
  for h: {Nat.is_le(Nat.add(a, b), c) == True{} : Bool}
  {Nat.is_le(a, Nat.sub(c, b)) == True{} : Bool}

def nat_le_sub_of_add_le(a, b, c, h):
  match b c:
    case 0n _:
      e1 = Equal.cong(Nat, Bool, x => Nat.is_le(a, x), Nat.sub(c, 0n), c, sub_zero_r(c))
      e2 = Equal.cong(Nat, Bool, x => Nat.is_le(x, c), a, Nat.add(a, 0n), Equal.sym(Nat, Nat.add(a, 0n), a, add_zero_r(a)))
      Equal.trans(Bool, Nat.is_le(a, Nat.sub(c, 0n)), Nat.is_le(a, c), True{}, e1,
        Equal.trans(Bool, Nat.is_le(a, c), Nat.is_le(Nat.add(a, 0n), c), True{}, e2, h))
    case 1n+bp 0n:
      h_succ = Equal.trans(Bool, Nat.is_le(1n+Nat.add(a, bp), 0n), Nat.is_le(Nat.add(a, 1n+bp), 0n), True{},
        Equal.cong(Nat, Bool, x => Nat.is_le(x, 0n), 1n+Nat.add(a, bp), Nat.add(a, 1n+bp), Equal.sym(Nat, Nat.add(a, 1n+bp), 1n+Nat.add(a, bp), add_succ_r(a, bp))), h)
      absurd({Nat.is_le(a, 0n) == True{} : Bool}, bool_false_ne_true(h_succ))
    case 1n+bp 1n+cp:
      h_succ = Equal.trans(Bool, Nat.is_le(1n+Nat.add(a, bp), 1n+cp), Nat.is_le(Nat.add(a, 1n+bp), 1n+cp), True{},
        Equal.cong(Nat, Bool, x => Nat.is_le(x, 1n+cp), 1n+Nat.add(a, bp), Nat.add(a, 1n+bp), Equal.sym(Nat, Nat.add(a, 1n+bp), 1n+Nat.add(a, bp), add_succ_r(a, bp))), h)
      nat_le_sub_of_add_le(a, bp, cp, h_succ)

law nat_add_le_of_le_sub:
  for +a: Nat
  for +b: Nat
  for +c: Nat
  for hbc: {Nat.is_le(b, c) == True{} : Bool}
  for h: {Nat.is_le(a, Nat.sub(c, b)) == True{} : Bool}
  {Nat.is_le(Nat.add(b, a), c) == True{} : Bool}

def nat_add_le_of_le_sub(a, b, c, hbc, h):
  h1 = nat_add_le_compat_l(b, a, Nat.sub(c, b), h)
  e = Equal.cong(Nat, Bool, x => Nat.is_le(Nat.add(b, a), x), Nat.add(b, Nat.sub(c, b)), c, nat_le_add_sub(c, b, hbc))
  Equal.trans(Bool, Nat.is_le(Nat.add(b, a), c), Nat.is_le(Nat.add(b, a), Nat.add(b, Nat.sub(c, b))), True{},
    Equal.sym(Bool, Nat.is_le(Nat.add(b, a), Nat.add(b, Nat.sub(c, b))), Nat.is_le(Nat.add(b, a), c), e), h1)

law nat_eq_add_succ_false:
  for m: Nat
  for k: Nat
  {Nat.is_eq(m, Nat.add(m, 1n+k)) == False{} : Bool}

def nat_eq_add_succ_false(m, k):
  match m:
    case 0n:
      {==}
    case 1n+mp:
      nat_eq_add_succ_false(mp, k)

law nat_le_false_of_lt:
  for a: Nat
  for b: Nat
  for h: {Nat.is_lt(a, b) == True{} : Bool}
  {Nat.is_le(b, a) == False{} : Bool}

def nat_le_false_of_lt(a, b, h):
  match a b:
    case 0n 0n:
      absurd({True{} == False{} : Bool}, bool_false_ne_true(h))
    case 0n 1n+bp:
      {==}
    case 1n+ap 0n:
      absurd({Nat.is_le(0n, 1n+ap) == False{} : Bool}, bool_false_ne_true(h))
    case 1n+ap 1n+bp:
      nat_le_false_of_lt(ap, bp, h)

law nat_lt_false_of_le:
  for a: Nat
  for b: Nat
  for h: {Nat.is_le(b, a) == True{} : Bool}
  {Nat.is_lt(a, b) == False{} : Bool}

def nat_lt_false_of_le(a, b, h):
  match a b:
    case 0n 0n:
      {==}
    case 0n 1n+bp:
      absurd({True{} == False{} : Bool}, bool_false_ne_true(h))
    case 1n+ap 0n:
      {==}
    case 1n+ap 1n+bp:
      nat_lt_false_of_le(ap, bp, h)

law nat_gt_zero_of_succ:
  for p: Nat
  {Nat.is_gt(1n+p, 0n) == True{} : Bool}

def nat_gt_zero_of_succ(p):
  {==}

law nat_horner_lt:
  for +d: Nat
  for +hi: Nat
  for +bm: Nat
  for +m: Nat
  for hd: {Nat.is_lt(d, 1n+bm) == True{} : Bool}
  for hhi: {Nat.is_lt(hi, m) == True{} : Bool}
  {Nat.is_lt(Nat.add(d, Nat.mul(1n+bm, hi)), Nat.mul(1n+bm, m)) == True{} : Bool}

def nat_horner_lt(d, hi, bm, m, hd, hhi):
  # 1 + (d + (1+bm)*hi) = (1+d) + (1+bm)*hi <= (1+bm) + (1+bm)*hi = (1+bm)*(1+hi) <= (1+bm)*m
  h_1d_le = Equal.trans(Bool, Nat.is_le(1n+d, 1n+bm), Nat.is_lt(d, 1n+bm), True{},
    Equal.sym(Bool, Nat.is_lt(d, 1n+bm), Nat.is_le(1n+d, 1n+bm), nat_lt_to_succ_le(d, 1n+bm)), hd)
  h_1hi_le = Equal.trans(Bool, Nat.is_le(1n+hi, m), Nat.is_lt(hi, m), True{},
    Equal.sym(Bool, Nat.is_lt(hi, m), Nat.is_le(1n+hi, m), nat_lt_to_succ_le(hi, m)), hhi)
  h_step1 = nat_add_le_compat_r(1n+d, 1n+bm, Nat.mul(1n+bm, hi), h_1d_le)
  e_mul = mul_succ_r(1n+bm, hi)
  h_step2 = Equal.trans(Bool,
    Nat.is_le(1n+Nat.add(d, Nat.mul(1n+bm, hi)), Nat.mul(1n+bm, 1n+hi)),
    Nat.is_le(1n+Nat.add(d, Nat.mul(1n+bm, hi)), Nat.add(1n+bm, Nat.mul(1n+bm, hi))),
    True{},
    Equal.cong(Nat, Bool, x => Nat.is_le(1n+Nat.add(d, Nat.mul(1n+bm, hi)), x), Nat.mul(1n+bm, 1n+hi), Nat.add(1n+bm, Nat.mul(1n+bm, hi)), e_mul),
    h_step1)
  h_step3 = nat_le_trans(1n+Nat.add(d, Nat.mul(1n+bm, hi)), Nat.mul(1n+bm, 1n+hi), Nat.mul(1n+bm, m),
    h_step2, nat_mul_le_compat_l(1n+bm, 1n+hi, m, h_1hi_le))
  Equal.trans(Bool,
    Nat.is_lt(Nat.add(d, Nat.mul(1n+bm, hi)), Nat.mul(1n+bm, m)),
    Nat.is_le(1n+Nat.add(d, Nat.mul(1n+bm, hi)), Nat.mul(1n+bm, m)),
    True{},
    nat_lt_to_succ_le(Nat.add(d, Nat.mul(1n+bm, hi)), Nat.mul(1n+bm, m)),
    h_step3)

law mod_one:
  for +a: Nat
  {Nat.mod(a, 1n) == 0n : Nat}

def mod_one_go(r: Nat, hlt: {Nat.is_lt(r, 1n) == True{} : Bool}) -> {r == 0n : Nat}:
  match r:
    case 0n:
      {==}
    case 1n:
      absurd({1n == 0n : Nat}, bool_false_ne_true(hlt))
    case 2n+rpp:
      absurd({2n+rpp == 0n : Nat}, bool_false_ne_true(hlt))

def mod_one(a):
  mod_one_go(Nat.mod(a, 1n), divmod_rem_lt(a, 0n))

law div_one:
  for +a: Nat
  {Nat.div(a, 1n) == a : Nat}

def div_one(a):
  e1 = divmod_euclid(a, 0n)
  e2 = Equal.cong(Nat, Nat, x => Nat.add(x, Nat.mod(a, 1n)), Nat.div(a, 1n), Nat.mul(Nat.div(a, 1n), 1n),
         Equal.sym(Nat, Nat.mul(Nat.div(a, 1n), 1n), Nat.div(a, 1n), mul_one_r(Nat.div(a, 1n))))
  e3 = Equal.cong(Nat, Nat, x => Nat.add(Nat.div(a, 1n), x), 0n, Nat.mod(a, 1n), Equal.sym(Nat, Nat.mod(a, 1n), 0n, mod_one(a)))
  e4 = Equal.sym(Nat, Nat.add(Nat.div(a, 1n), 0n), Nat.div(a, 1n), add_zero_r(Nat.div(a, 1n)))
  Equal.trans(Nat, Nat.div(a, 1n), Nat.add(Nat.div(a, 1n), Nat.mod(a, 1n)), a,
    Equal.trans(Nat, Nat.div(a, 1n), Nat.add(Nat.div(a, 1n), 0n), Nat.add(Nat.div(a, 1n), Nat.mod(a, 1n)), e4, e3),
    Equal.trans(Nat, Nat.add(Nat.div(a, 1n), Nat.mod(a, 1n)), Nat.add(Nat.mul(Nat.div(a, 1n), 1n), Nat.mod(a, 1n)), a, e2, e1))

law div_lt_of_lt_mul:
  for +a: Nat
  for +bp: Nat
  for +m: Nat
  for h: {Nat.is_lt(a, Nat.mul(1n+bp, m)) == True{} : Bool}
  {Nat.is_lt(Nat.div(a, 1n+bp), m) == True{} : Bool}

def div_lt_of_lt_mul_go(
  +a: Nat, +bp: Nat, +m: Nat, +ok: Bool,
  h: {Nat.is_lt(a, Nat.mul(1n+bp, m)) == True{} : Bool},
  eok: {Nat.is_lt(Nat.div(a, 1n+bp), m) == ok : Bool}
) -> {ok == True{} : Bool}:
  match ok:
    case True{}:
      {==}
    case False{}:
      h_le = nat_lt_false_implies_le(Nat.div(a, 1n+bp), m, eok)
      h_mul_le = nat_mul_le_compat_l(1n+bp, m, Nat.div(a, 1n+bp), h_le)
      +q = Nat.div(a, 1n+bp)
      +r = Nat.mod(a, 1n+bp)
      e_comm = mul_comm(q, 1n+bp)
      h_qb_le_a = Equal.trans(Bool,
        Nat.is_le(Nat.mul(1n+bp, q), a),
        Nat.is_le(Nat.mul(q, 1n+bp), a),
        True{},
        Equal.cong(Nat, Bool, x => Nat.is_le(x, a), Nat.mul(1n+bp, q), Nat.mul(q, 1n+bp), Equal.sym(Nat, Nat.mul(q, 1n+bp), Nat.mul(1n+bp, q), e_comm)),
        Equal.trans(Bool,
          Nat.is_le(Nat.mul(q, 1n+bp), a),
          Nat.is_le(Nat.mul(q, 1n+bp), Nat.add(Nat.mul(q, 1n+bp), r)),
          True{},
          Equal.cong(Nat, Bool, x => Nat.is_le(Nat.mul(q, 1n+bp), x), a, Nat.add(Nat.mul(q, 1n+bp), r),
            Equal.sym(Nat, Nat.add(Nat.mul(q, 1n+bp), r), a, divmod_euclid(a, bp))),
          nat_le_add_r(Nat.mul(q, 1n+bp), r)))
      h_bm_le_a = nat_le_trans(Nat.mul(1n+bp, m), Nat.mul(1n+bp, q), a, h_mul_le, h_qb_le_a)
      absurd({False{} == True{} : Bool}, nat_lt_not_le(a, Nat.mul(1n+bp, m), h, h_bm_le_a))

def div_lt_of_lt_mul(a, bp, m, h):
  div_lt_of_lt_mul_go(a, bp, m, Nat.is_lt(Nat.div(a, 1n+bp), m), h, {==})

law mul_succ_pred_eq:
  for +xp: Nat
  for +yp: Nat
  {1n+Nat.add(xp, Nat.mul(yp, 1n+xp)) == Nat.mul(1n+xp, 1n+yp) : Nat}

def mul_succ_pred_eq(xp, yp):
  +x = {1n+xp : Nat}
  e_xy1 = Equal.sym(Nat, Nat.mul(x, 1n+yp), Nat.add(x, Nat.mul(x, yp)), mul_succ_r(x, yp))
  e_xy2 = Equal.cong(Nat, Nat, v => Nat.add(x, v), Nat.mul(yp, x), Nat.mul(x, yp), mul_comm(yp, x))
  Equal.trans(Nat, 1n+Nat.add(xp, Nat.mul(yp, x)), Nat.add(x, Nat.mul(x, yp)), Nat.mul(x, 1n+yp), e_xy2, e_xy1)

law div_div_mul:
  for +a: Nat
  for +xp: Nat
  for +yp: Nat
  {Nat.div(Nat.div(a, 1n+xp), 1n+yp) == Nat.div(a, Nat.mul(1n+xp, 1n+yp)) : Nat}

def div_div_mul(a, xp, yp):
  +x = {1n+xp : Nat}
  +y = {1n+yp : Nat}
  +xy_pred = Nat.add(xp, Nat.mul(yp, x))
  +q1 = Nat.div(a, x)
  +r1 = Nat.mod(a, x)
  +q2 = Nat.div(q1, y)
  +r2 = Nat.mod(q1, y)
  +r_comb = Nat.add(r1, Nat.mul(x, r2))
  # Show r_comb < x * y
  h_rcomb_lt_xy = nat_horner_lt(r1, r2, xp, y, divmod_rem_lt(a, xp), divmod_rem_lt(q1, yp))
  h_rcomb_lt = Equal.trans(Bool,
    Nat.is_lt(r_comb, 1n+xy_pred),
    Nat.is_lt(r_comb, Nat.mul(x, y)),
    True{},
    Equal.cong(Nat, Bool, v => Nat.is_lt(r_comb, v), 1n+xy_pred, Nat.mul(x, y), mul_succ_pred_eq(xp, yp)),
    h_rcomb_lt_xy)
  # Show q2 * (1+xy_pred) + r_comb == a
  # a = q1*x + r1 = (q2*y + r2)*x + r1 = q2*(y*x) + r2*x + r1 = q2*(x*y) + (r1 + x*r2)
  e_q1 = Equal.sym(Nat, Nat.add(Nat.mul(q2, y), r2), q1, divmod_euclid(q1, yp))
  s1 = Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(v, x), r1), q1, Nat.add(Nat.mul(q2, y), r2), e_q1)
  s2 = Equal.cong(Nat, Nat, v => Nat.add(v, r1), Nat.mul(Nat.add(Nat.mul(q2, y), r2), x), Nat.add(Nat.mul(Nat.mul(q2, y), x), Nat.mul(r2, x)), mul_add_distr_r(Nat.mul(q2, y), r2, x))
  s3 = add_assoc(Nat.mul(Nat.mul(q2, y), x), Nat.mul(r2, x), r1)
  e_yx = Equal.trans(Nat, Nat.mul(Nat.mul(q2, y), x), Nat.mul(q2, Nat.mul(y, x)), Nat.mul(q2, Nat.mul(x, y)),
    mul_assoc(q2, y, x), Equal.cong(Nat, Nat, v => Nat.mul(q2, v), Nat.mul(y, x), Nat.mul(x, y), mul_comm(y, x)))
  e_rx = Equal.trans(Nat, Nat.add(Nat.mul(r2, x), r1), Nat.add(Nat.mul(x, r2), r1), Nat.add(r1, Nat.mul(x, r2)),
    Equal.cong(Nat, Nat, v => Nat.add(v, r1), Nat.mul(r2, x), Nat.mul(x, r2), mul_comm(r2, x)),
    add_comm(Nat.mul(x, r2), r1))
  s4 = Equal.cong(Nat, Nat, v => Nat.add(v, Nat.add(Nat.mul(r2, x), r1)), Nat.mul(Nat.mul(q2, y), x), Nat.mul(q2, Nat.mul(x, y)), e_yx)
  s5 = Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(q2, Nat.mul(x, y)), v), Nat.add(Nat.mul(r2, x), r1), r_comb, e_rx)
  e_a_to_xy = Equal.trans(Nat, a, Nat.add(Nat.mul(q1, x), r1), Nat.add(Nat.mul(q2, Nat.mul(x, y)), r_comb),
    Equal.sym(Nat, Nat.add(Nat.mul(q1, x), r1), a, divmod_euclid(a, xp)),
    Equal.trans(Nat, Nat.add(Nat.mul(q1, x), r1), Nat.add(Nat.mul(Nat.mul(q2, y), x), Nat.add(Nat.mul(r2, x), r1)), Nat.add(Nat.mul(q2, Nat.mul(x, y)), r_comb),
      Equal.trans(Nat, Nat.add(Nat.mul(q1, x), r1), Nat.add(Nat.add(Nat.mul(Nat.mul(q2, y), x), Nat.mul(r2, x)), r1), Nat.add(Nat.mul(Nat.mul(q2, y), x), Nat.add(Nat.mul(r2, x), r1)),
        Equal.trans(Nat, Nat.add(Nat.mul(q1, x), r1), Nat.add(Nat.mul(Nat.add(Nat.mul(q2, y), r2), x), r1), Nat.add(Nat.add(Nat.mul(Nat.mul(q2, y), x), Nat.mul(r2, x)), r1), s1, s2), s3),
      Equal.trans(Nat, Nat.add(Nat.mul(Nat.mul(q2, y), x), Nat.add(Nat.mul(r2, x), r1)), Nat.add(Nat.mul(q2, Nat.mul(x, y)), Nat.add(Nat.mul(r2, x), r1)), Nat.add(Nat.mul(q2, Nat.mul(x, y)), r_comb), s4, s5)))
  e_div_eq = Equal.trans(Nat,
    q2,
    Nat.div(Nat.add(Nat.mul(q2, 1n+xy_pred), r_comb), 1n+xy_pred),
    Nat.div(a, 1n+xy_pred),
    Equal.sym(Nat, Nat.div(Nat.add(Nat.mul(q2, 1n+xy_pred), r_comb), 1n+xy_pred), q2, div_add_mul(q2, r_comb, xy_pred, h_rcomb_lt)),
    Equal.cong(Nat, Nat, v => Nat.div(v, 1n+xy_pred), Nat.add(Nat.mul(q2, 1n+xy_pred), r_comb), a,
      Equal.trans(Nat, Nat.add(Nat.mul(q2, 1n+xy_pred), r_comb), Nat.add(Nat.mul(q2, Nat.mul(x, y)), r_comb), a,
        Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(q2, v), r_comb), 1n+xy_pred, Nat.mul(x, y), mul_succ_pred_eq(xp, yp)),
        Equal.sym(Nat, a, Nat.add(Nat.mul(q2, Nat.mul(x, y)), r_comb), e_a_to_xy))))
  Equal.trans(Nat, q2, Nat.div(a, 1n+xy_pred), Nat.div(a, Nat.mul(x, y)), e_div_eq,
    Equal.cong(Nat, Nat, v => Nat.div(a, v), 1n+xy_pred, Nat.mul(x, y), mul_succ_pred_eq(xp, yp)))

# --- Generic Pro-Rata Share Distribution Conservation ---

def nat_list_sum(xs: List<&2, Nat>) -> Nat:
  match xs:
    case Nil{}:
      0n
    case x <> rest:
      Nat.add(x, nat_list_sum(rest))

def map_div(xs: List<&2, Nat>, +denom: Nat) -> List<&2, Nat>:
  match xs:
    case Nil{}:
      Nil{}
    case x <> rest:
      Nat.div(x, denom) <> map_div(rest, denom)

def pro_rata_shares_pos(ws: List<&2, Nat>, +pool: Nat, +d: Nat) -> List<&2, Nat>:
  match ws:
    case Nil{}:
      Nil{}
    case w <> rest:
      Nat.div(Nat.mul(pool, w), d) <> pro_rata_shares_pos(rest, pool, d)

def pro_rata_shares(+pool: Nat, ws: List<&2, Nat>, +denom: Nat) -> List<&2, Nat>:
  match denom:
    case 0n:
      Nil{}
    case 1n+dp:
      pro_rata_shares_pos(ws, pool, 1n+dp)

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

law nat_mul_le_cancel_r_go:
  for b_le: Bool
  for +a: Nat
  for +b: Nat
  for +dp: Nat
  for eq: {Nat.is_le(a, b) == b_le : Bool}
  for h: {Nat.is_le(Nat.mul(a, 1n+dp), Nat.mul(b, 1n+dp)) == True{} : Bool}
  {b_le == True{} : Bool}

def nat_mul_le_cancel_r_go(b_le, a, b, dp, eq, h):
  match b_le:
    case True{}:
      {==}
    case False{}:
      h_lt_ba = nat_le_false_implies_lt(a, b, eq)
      h_succ_le = Equal.trans(Bool, Nat.is_le(1n+b, a), Nat.is_lt(b, a), True{}, Equal.sym(Bool, Nat.is_lt(b, a), Nat.is_le(1n+b, a), nat_lt_to_succ_le(b, a)), h_lt_ba)
      h_mul1 = nat_mul_le_compat_r(1n+b, a, 1n+dp, h_succ_le)
      h_mul2 = nat_le_trans(Nat.mul(1n+b, 1n+dp), Nat.mul(a, 1n+dp), Nat.mul(b, 1n+dp), h_mul1, h)
      h_lt_self = nat_lt_add_r(Nat.mul(b, 1n+dp), dp)
      absurd({False{} == True{} : Bool}, bool_true_ne_false(Equal.trans(Bool, True{}, Nat.is_le(Nat.mul(1n+b, 1n+dp), Nat.mul(b, 1n+dp)), False{}, Equal.sym(Bool, Nat.is_le(Nat.mul(1n+b, 1n+dp), Nat.mul(b, 1n+dp)), True{}, h_mul2), nat_le_false_of_lt(Nat.mul(b, 1n+dp), Nat.mul(1n+b, 1n+dp), h_lt_self))))

law nat_mul_le_cancel_r:
  for +a: Nat
  for +b: Nat
  for +dp: Nat
  for h: {Nat.is_le(Nat.mul(a, 1n+dp), Nat.mul(b, 1n+dp)) == True{} : Bool}
  {Nat.is_le(a, b) == True{} : Bool}

def nat_mul_le_cancel_r(a, b, dp, h):
  nat_mul_le_cancel_r_go(Nat.is_le(a, b), a, b, dp, {==}, h)

law nat_div_le_of_mul_le:
  for +a: Nat
  for +b: Nat
  for +dp: Nat
  for h: {Nat.is_le(a, Nat.mul(b, 1n+dp)) == True{} : Bool}
  {Nat.is_le(Nat.div(a, 1n+dp), b) == True{} : Bool}

def nat_div_le_of_mul_le(a, b, dp, h):
  +d = {1n+dp : Nat}
  +q = Nat.div(a, d)
  +r = Nat.mod(a, d)
  h_qd_le_a = Equal.trans(Bool,
    Nat.is_le(Nat.mul(q, d), a),
    Nat.is_le(Nat.mul(q, d), Nat.add(Nat.mul(q, d), r)),
    True{},
    Equal.cong(Nat, Bool, v => Nat.is_le(Nat.mul(q, d), v), a, Nat.add(Nat.mul(q, d), r), Equal.sym(Nat, Nat.add(Nat.mul(q, d), r), a, divmod_euclid(a, dp))),
    nat_le_add_r(Nat.mul(q, d), r))
  h_qd_le_bd = nat_le_trans(Nat.mul(q, d), a, Nat.mul(b, d), h_qd_le_a, h)
  nat_mul_le_cancel_r(q, b, dp, h_qd_le_bd)

law nat_le_div_of_mul_le_go:
  for c: Bool
  for +a: Nat
  for +q: Nat
  for +d: Nat
  for eq: {Nat.is_le(a, q) == c : Bool}
  for h_ad_lt_sqd: {Nat.is_lt(Nat.mul(a, d), Nat.mul(1n+q, d)) == True{} : Bool}
  {c == True{} : Bool}

def nat_le_div_of_mul_le_go(c, a, q, d, eq, h_ad_lt_sqd):
  match c:
    case True{}:
      {==}
    case False{}:
      h_q_lt_a = nat_le_false_implies_lt(a, q, eq)
      h_sq_le_a = Equal.trans(Bool, Nat.is_le(1n+q, a), Nat.is_lt(q, a), True{}, Equal.sym(Bool, Nat.is_lt(q, a), Nat.is_le(1n+q, a), nat_lt_to_succ_le(q, a)), h_q_lt_a)
      h_sqd_le_ad = nat_mul_le_compat_r(1n+q, a, d, h_sq_le_a)
      absurd({False{} == True{} : Bool}, bool_true_ne_false(Equal.trans(Bool, True{}, Nat.is_le(Nat.mul(1n+q, d), Nat.mul(a, d)), False{}, Equal.sym(Bool, Nat.is_le(Nat.mul(1n+q, d), Nat.mul(a, d)), True{}, h_sqd_le_ad), nat_le_false_of_lt(Nat.mul(a, d), Nat.mul(1n+q, d), h_ad_lt_sqd))))

law nat_le_div_of_mul_le:
  for +a: Nat
  for +b: Nat
  for +dp: Nat
  for h: {Nat.is_le(Nat.mul(a, 1n+dp), b) == True{} : Bool}
  {Nat.is_le(a, Nat.div(b, 1n+dp)) == True{} : Bool}

def nat_le_div_of_mul_le(a, b, dp, h):
  +d = {1n+dp : Nat}
  +q = Nat.div(b, d)
  +r = Nat.mod(b, d)
  h_r_lt_d = divmod_rem_lt(b, dp)
  h_b_lt_sqd = Equal.trans(Bool,
    Nat.is_lt(b, Nat.mul(1n+q, d)),
    Nat.is_lt(Nat.add(Nat.mul(q, d), r), Nat.add(Nat.mul(q, d), d)),
    True{},
    Equal.trans(Bool,
      Nat.is_lt(b, Nat.mul(1n+q, d)),
      Nat.is_lt(Nat.add(Nat.mul(q, d), r), Nat.mul(1n+q, d)),
      Nat.is_lt(Nat.add(Nat.mul(q, d), r), Nat.add(Nat.mul(q, d), d)),
      Equal.cong(Nat, Bool, v => Nat.is_lt(v, Nat.mul(1n+q, d)), b, Nat.add(Nat.mul(q, d), r), Equal.sym(Nat, Nat.add(Nat.mul(q, d), r), b, divmod_euclid(b, dp))),
      Equal.cong(Nat, Bool, v => Nat.is_lt(Nat.add(Nat.mul(q, d), r), v), Nat.mul(1n+q, d), Nat.add(Nat.mul(q, d), d), add_comm(d, Nat.mul(q, d)))),
    nat_add_lt_compat_l(Nat.mul(q, d), r, d, h_r_lt_d))
  h_ad_lt_sqd = nat_le_trans_lt(Nat.mul(a, d), b, Nat.mul(1n+q, d), h, h_b_lt_sqd)
  nat_le_div_of_mul_le_go(Nat.is_le(a, q), a, q, d, {==}, h_ad_lt_sqd)

law floor_div_add_le:
  for +a: Nat
  for +b: Nat
  for +dp: Nat
  {Nat.is_le(Nat.add(Nat.div(a, 1n+dp), Nat.div(b, 1n+dp)), Nat.div(Nat.add(a, b), 1n+dp)) == True{} : Bool}

def floor_div_add_le(a, b, dp):
  +d = {1n+dp : Nat}
  +qa = Nat.div(a, d)
  +ra = Nat.mod(a, d)
  +qb = Nat.div(b, d)
  +rb = Nat.mod(b, d)
  h_qa = Equal.trans(Bool,
    Nat.is_le(Nat.mul(qa, d), a),
    Nat.is_le(Nat.mul(qa, d), Nat.add(Nat.mul(qa, d), ra)),
    True{},
    Equal.cong(Nat, Bool, v => Nat.is_le(Nat.mul(qa, d), v), a, Nat.add(Nat.mul(qa, d), ra), Equal.sym(Nat, Nat.add(Nat.mul(qa, d), ra), a, divmod_euclid(a, dp))),
    nat_le_add_r(Nat.mul(qa, d), ra))
  h_qb = Equal.trans(Bool,
    Nat.is_le(Nat.mul(qb, d), b),
    Nat.is_le(Nat.mul(qb, d), Nat.add(Nat.mul(qb, d), rb)),
    True{},
    Equal.cong(Nat, Bool, v => Nat.is_le(Nat.mul(qb, d), v), b, Nat.add(Nat.mul(qb, d), rb), Equal.sym(Nat, Nat.add(Nat.mul(qb, d), rb), b, divmod_euclid(b, dp))),
    nat_le_add_r(Nat.mul(qb, d), rb))
  h_sum_le = nat_add_le_compat(Nat.mul(qa, d), a, Nat.mul(qb, d), b, h_qa, h_qb)
  h_mul_le = Equal.trans(Bool,
    Nat.is_le(Nat.mul(Nat.add(qa, qb), d), Nat.add(a, b)),
    Nat.is_le(Nat.add(Nat.mul(qa, d), Nat.mul(qb, d)), Nat.add(a, b)),
    True{},
    Equal.cong(Nat, Bool, v => Nat.is_le(v, Nat.add(a, b)), Nat.mul(Nat.add(qa, qb), d), Nat.add(Nat.mul(qa, d), Nat.mul(qb, d)), mul_add_distr_r(qa, qb, d)),
    h_sum_le)
  nat_le_div_of_mul_le(Nat.add(qa, qb), Nat.add(a, b), dp, h_mul_le)

law floor_div_list_sum_le:
  for +xs: List<&2, Nat>
  for +dp: Nat
  {Nat.is_le(nat_list_sum(map_div(xs, 1n+dp)), Nat.div(nat_list_sum(xs), 1n+dp)) == True{} : Bool}

def floor_div_list_sum_le(xs, dp):
  match xs:
    case Nil{}:
      {==}
    case x <> rest:
      ih = floor_div_list_sum_le(rest, dp)
      h1 = nat_add_le_compat_l(Nat.div(x, 1n+dp), nat_list_sum(map_div(rest, 1n+dp)), Nat.div(nat_list_sum(rest), 1n+dp), ih)
      h2 = floor_div_add_le(x, nat_list_sum(rest), dp)
      nat_le_trans(
        Nat.add(Nat.div(x, 1n+dp), nat_list_sum(map_div(rest, 1n+dp))),
        Nat.add(Nat.div(x, 1n+dp), Nat.div(nat_list_sum(rest), 1n+dp)),
        Nat.div(Nat.add(x, nat_list_sum(rest)), 1n+dp),
        h1, h2)

law pro_rata_sum_le_div:
  for +pool: Nat
  for +ws: List<&2, Nat>
  for +dp: Nat
  {Nat.is_le(nat_list_sum(pro_rata_shares(pool, ws, 1n+dp)), Nat.div(Nat.mul(pool, nat_list_sum(ws)), 1n+dp)) == True{} : Bool}

def pro_rata_sum_le_div(pool, ws, dp):
  match ws:
    case Nil{}:
      nat_le_zero(Nat.div(Nat.mul(pool, 0n), 1n+dp))
    case w <> rest:
      ih = pro_rata_sum_le_div(pool, rest, dp)
      h1 = nat_add_le_compat_l(
        Nat.div(Nat.mul(pool, w), 1n+dp),
        nat_list_sum(pro_rata_shares(pool, rest, 1n+dp)),
        Nat.div(Nat.mul(pool, nat_list_sum(rest)), 1n+dp),
        ih)
      h2 = floor_div_add_le(Nat.mul(pool, w), Nat.mul(pool, nat_list_sum(rest)), dp)
      h3 = Equal.trans(Bool,
        Nat.is_le(Nat.add(Nat.div(Nat.mul(pool, w), 1n+dp), Nat.div(Nat.mul(pool, nat_list_sum(rest)), 1n+dp)),
                  Nat.div(Nat.mul(pool, Nat.add(w, nat_list_sum(rest))), 1n+dp)),
        Nat.is_le(Nat.add(Nat.div(Nat.mul(pool, w), 1n+dp), Nat.div(Nat.mul(pool, nat_list_sum(rest)), 1n+dp)),
                  Nat.div(Nat.add(Nat.mul(pool, w), Nat.mul(pool, nat_list_sum(rest))), 1n+dp)),
        True{},
        Equal.cong(Nat, Bool,
          v => Nat.is_le(Nat.add(Nat.div(Nat.mul(pool, w), 1n+dp), Nat.div(Nat.mul(pool, nat_list_sum(rest)), 1n+dp)), Nat.div(v, 1n+dp)),
          Nat.mul(pool, Nat.add(w, nat_list_sum(rest))),
          Nat.add(Nat.mul(pool, w), Nat.mul(pool, nat_list_sum(rest))),
          mul_add_distr_l(pool, w, nat_list_sum(rest))),
        h2)
      nat_le_trans(
        Nat.add(Nat.div(Nat.mul(pool, w), 1n+dp), nat_list_sum(pro_rata_shares(pool, rest, 1n+dp))),
        Nat.add(Nat.div(Nat.mul(pool, w), 1n+dp), Nat.div(Nat.mul(pool, nat_list_sum(rest)), 1n+dp)),
        Nat.div(Nat.mul(pool, Nat.add(w, nat_list_sum(rest))), 1n+dp),
        h1, h3)

law share_distribution_conserves_pool:
  for +pool: Nat
  for +ws: List<&2, Nat>
  for +denom: Nat
  for hle: {Nat.is_le(nat_list_sum(ws), denom) == True{} : Bool}
  {Nat.is_le(nat_list_sum(pro_rata_shares(pool, ws, denom)), pool) == True{} : Bool}

def share_distribution_conserves_pool(pool, ws, denom, hle):
  match denom:
    case 0n:
      nat_le_zero(pool)
    case 1n+dp:
      h1 = pro_rata_sum_le_div(pool, ws, dp)
      h_mul = nat_mul_le_compat_l(pool, nat_list_sum(ws), 1n+dp, hle)
      h2 = nat_div_le_of_mul_le(Nat.mul(pool, nat_list_sum(ws)), pool, dp, h_mul)
      nat_le_trans(nat_list_sum(pro_rata_shares(pool, ws, 1n+dp)), Nat.div(Nat.mul(pool, nat_list_sum(ws)), 1n+dp), pool, h1, h2)
