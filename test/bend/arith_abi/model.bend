import Base
import ../common/arith.bend as Arith

# Phase 0 formal model: Uint256 multi-limb arithmetic, TruncDiv vs FloorDiv,
# ToBytes32 vs ToMinimalBytes, Bech32 ConvertBits (5<->8, pad=true),
# Zenon Binary ABI (aliasing budget, repack, trailing bytes, strict bool,
# fixed dynamic array T[N]), and JSON MaxAmountDigits=77.
# Zero @unsafe, zero ?TODO, strict left-to-right structural termination.

# =============================================================================
# 1. Division & Signed FloorDiv vs TruncDiv
# =============================================================================

def model_divmod(a: Nat, b: Nat) -> Nat & Nat:
  Nat.divmod(a, b)

def model_trunc_div(a: Arith.Int, b: Nat) -> Arith.Int:
  Arith.Int.trunc_div(a, b)

def model_floor_div(a: Arith.Int, +b: Nat) -> Arith.Int:
  match a:
    case Arith.Pos{m}:
      Arith.Pos{Nat.div(m, b)}
    case Arith.Neg{p}:
      Arith.Int.neg_of_nat(Arith.ceil_div(1n+p, b))

def expected_neg_floor_from_trunc_go(p: Nat, bp: Nat, rem: Nat) -> Arith.Int:
  match rem:
    case 0n:
      model_trunc_div(Arith.Neg{p}, 1n+bp)
    case 1n+_:
      Arith.Int.pred(model_trunc_div(Arith.Neg{p}, 1n+bp))

def expected_neg_floor_from_trunc(+p: Nat, +bp: Nat) -> Arith.Int:
  expected_neg_floor_from_trunc_go(p, bp, Nat.mod(1n+p, 1n+bp))

# =============================================================================
# 2. 4-Limb Little-Endian Uint256 (Parameterized by Limb Radix B = 1 + bm)
# =============================================================================

type U256 is Data:
  U4{l0: Nat, l1: Nat, l2: Nat, l3: Nat}

type LimbStep is Data:
  LStep{digit: Nat, carry: Nat}

type AddRes is Data:
  AddOut{val: U256, carry: Nat}

type SubRes is Data:
  SubOut{val: U256, borrow: Nat}

type MulRes is Data:
  MulOut{val: U256, overflow: Bool}

def step_digit(s: LimbStep) -> Nat:
  match s:
    case LStep{d, _}:
      d

def step_carry(s: LimbStep) -> Nat:
  match s:
    case LStep{_, c}:
      c

def u256_radix4(+base: Nat) -> Nat:
  Nat.mul(base, Nat.mul(base, Nat.mul(base, base)))

def u256_valid(+base: Nat, x: U256) -> Bool:
  match x:
    case U4{l0, l1, l2, l3}:
      Bool.and(Nat.is_lt(l0, base),
        Bool.and(Nat.is_lt(l1, base),
          Bool.and(Nat.is_lt(l2, base), Nat.is_lt(l3, base))))

def u256_val(+base: Nat, x: U256) -> Nat:
  match x:
    case U4{l0, l1, l2, l3}:
      Nat.add(l0, Nat.mul(base, Nat.add(l1, Nat.mul(base, Nat.add(l2, Nat.mul(base, l3))))))

def u256_is_eq(a: U256, b: U256) -> Bool:
  match a b:
    case U4{a0, a1, a2, a3} U4{b0, b1, b2, b3}:
      Bool.and(Nat.is_eq(a0, b0),
        Bool.and(Nat.is_eq(a1, b1),
          Bool.and(Nat.is_eq(a2, b2), Nat.is_eq(a3, b3))))

def add_limb_branch(base: Nat, +s: Nat, fits: Bool) -> LimbStep:
  match fits:
    case True{}:
      LStep{s, 0n}
    case False{}:
      LStep{Nat.sub(s, base), 1n}

def add_limb(+base: Nat, a: Nat, b: Nat, cin: Nat) -> LimbStep:
  +s = Nat.add(Nat.add(a, b), cin)
  add_limb_branch(base, s, Nat.is_lt(s, base))

def u256_add(+base: Nat, a: U256, b: U256) -> AddRes:
  match a b:
    case U4{a0, a1, a2, a3} U4{b0, b1, b2, b3}:
      +st0 = add_limb(base, a0, b0, 0n)
      +st1 = add_limb(base, a1, b1, step_carry(st0))
      +st2 = add_limb(base, a2, b2, step_carry(st1))
      +st3 = add_limb(base, a3, b3, step_carry(st2))
      AddOut{U4{step_digit(st0), step_digit(st1), step_digit(st2), step_digit(st3)}, step_carry(st3)}

def add_res_val(r: AddRes) -> U256:
  match r:
    case AddOut{val, _}:
      val

def add_res_carry(r: AddRes) -> Nat:
  match r:
    case AddOut{_, carry}:
      carry

def sub_limb_branch(base: Nat, +a: Nat, +subtrahend: Nat, fits: Bool) -> LimbStep:
  match fits:
    case True{}:
      LStep{Nat.sub(a, subtrahend), 0n}
    case False{}:
      LStep{Nat.sub(Nat.add(a, base), subtrahend), 1n}

def sub_limb(+base: Nat, +a: Nat, b: Nat, bin: Nat) -> LimbStep:
  +subtrahend = Nat.add(b, bin)
  sub_limb_branch(base, a, subtrahend, Nat.is_le(subtrahend, a))

def u256_sub(+base: Nat, a: U256, b: U256) -> SubRes:
  match a b:
    case U4{a0, a1, a2, a3} U4{b0, b1, b2, b3}:
      +st0 = sub_limb(base, a0, b0, 0n)
      +st1 = sub_limb(base, a1, b1, step_carry(st0))
      +st2 = sub_limb(base, a2, b2, step_carry(st1))
      +st3 = sub_limb(base, a3, b3, step_carry(st2))
      SubOut{U4{step_digit(st0), step_digit(st1), step_digit(st2), step_digit(st3)}, step_carry(st3)}

def sub_res_val(r: SubRes) -> U256:
  match r:
    case SubOut{val, _}:
      val

def sub_res_borrow(r: SubRes) -> Nat:
  match r:
    case SubOut{_, borrow}:
      borrow

def u256_mul(+base: Nat, a: U256, b: U256) -> MulRes:
  match a b:
    case U4{+a0, +a1, +a2, +a3} U4{+b0, +b1, +b2, +b3}:
      +p0 = Nat.mul(a0, b0)
      r0 = Nat.mod(p0, base)
      c1 = Nat.div(p0, base)
      +p1 = Nat.add(c1, Nat.add(Nat.mul(a0, b1), Nat.mul(a1, b0)))
      r1 = Nat.mod(p1, base)
      c2 = Nat.div(p1, base)
      +p2 = Nat.add(c2, Nat.add(Nat.mul(a0, b2), Nat.add(Nat.mul(a1, b1), Nat.mul(a2, b0))))
      r2 = Nat.mod(p2, base)
      c3 = Nat.div(p2, base)
      +p3 = Nat.add(c3, Nat.add(Nat.mul(a0, b3), Nat.add(Nat.mul(a1, b2), Nat.add(Nat.mul(a2, b1), Nat.mul(a3, b0)))))
      r3 = Nat.mod(p3, base)
      c4 = Nat.div(p3, base)
      hi4 = Nat.add(Nat.mul(a1, b3), Nat.add(Nat.mul(a2, b2), Nat.mul(a3, b1)))
      hi5 = Nat.add(Nat.mul(a2, b3), Nat.mul(a3, b2))
      hi6 = Nat.mul(a3, b3)
      hi_total = Nat.add(c4, Nat.add(hi4, Nat.mul(base, Nat.add(hi5, Nat.mul(base, hi6)))))
      MulOut{U4{r0, r1, r2, r3}, Nat.is_gt(hi_total, 0n)}

def mul_res_val(r: MulRes) -> U256:
  match r:
    case MulOut{val, _}:
      val

def mul_res_overflow(r: MulRes) -> Bool:
  match r:
    case MulOut{_, ov}:
      ov

# =============================================================================
# 3. Fixed-Width Big-Endian (ToBytes32) vs Minimal Big-Endian (ToMinimalBytes)
# =============================================================================

def nat_list_eq(xs: List<&2, Nat>, ys: List<&2, Nat>) -> Bool:
  match xs ys:
    case Nil{} Nil{}:
      True{}
    case x <> xt y <> yt:
      Bool.and(Nat.is_eq(x, y), nat_list_eq(xt, yt))
    case _ _:
      False{}

def all_lt(bs: List<&2, Nat>, +rad: Nat) -> Bool:
  match bs:
    case Nil{}:
      True{}
    case h <> t:
      Bool.and(Nat.is_lt(h, rad), all_lt(t, rad))

def to_bytes_le(k: Nat, +rad: Nat, +n: Nat) -> List<&2, Nat>:
  match k:
    case 0n:
      Nil{}
    case 1n+kp:
      Nat.mod(n, rad) <> to_bytes_le(kp, rad, Nat.div(n, rad))

def to_bytes_be(k: Nat, +rad: Nat, +n: Nat) -> List<&2, Nat>:
  List.reverse(&2, Nat, to_bytes_le(k, rad, n))

def from_bytes_le(bs: List<&2, Nat>, +rad: Nat) -> Nat:
  match bs:
    case Nil{}:
      0n
    case h <> t:
      Nat.add(h, Nat.mul(rad, from_bytes_le(t, rad)))

def from_bytes_be_acc(bs: List<&2, Nat>, +rad: Nat, acc: Nat) -> Nat:
  match bs:
    case Nil{}:
      acc
    case h <> t:
      from_bytes_be_acc(t, rad, Nat.add(Nat.mul(acc, rad), h))

def from_bytes_be(+rad: Nat, bs: List<&2, Nat>) -> Nat:
  from_bytes_be_acc(bs, rad, 0n)

def minimal_empty_result() -> List<&2, Nat>:
  Nil{}

def strip_leading_zeros(bs: List<&2, Nat>) -> List<&2, Nat>:
  match bs:
    case Nil{}:
      minimal_empty_result()
    case Con{0n, rest}:
      strip_leading_zeros(rest)
    case Con{1n+p, rest}:
      Con{1n+p, rest}

def to_minimal_bytes(k: Nat, +rad: Nat, +n: Nat) -> List<&2, Nat>:
  strip_leading_zeros(to_bytes_be(k, rad, n))

def has_no_leading_zero(bs: List<&2, Nat>) -> Bool:
  match bs:
    case Nil{}:
      True{}
    case Con{0n, _}:
      False{}
    case Con{1n+_, _}:
      True{}

# =============================================================================
# 4. Bech32 ConvertBits (8 -> 5 and 5 -> 8, Zenon pad=True rule)
# =============================================================================

def r32() -> Nat:
  32n

def r64() -> Nat:
  64n

def r128() -> Nat:
  128n

def r256() -> Nat:
  256n

def pow2_small(k: Nat) -> Nat:
  match k:
    case 0n:
      1n
    case 1n:
      2n
    case 2n:
      4n
    case 3n:
      8n
    case 4n:
      16n
    case 5n:
      r32()
    case 6n:
      r64()
    case 7n:
      r128()
    case _:
      r256()

type BitStep is Data:
  BStep{out: List<&2, Nat>, acc: Nat, bits: Nat}

def bstep_out(s: BitStep) -> List<&2, Nat>:
  match s:
    case BStep{out, _, _}:
      out

def bstep_acc(s: BitStep) -> Nat:
  match s:
    case BStep{_, acc, _}:
      acc

def bstep_bits(s: BitStep) -> Nat:
  match s:
    case BStep{_, _, bits}:
      bits

def convert_bits_8_to_5_tail(pad: Bool, acc: Nat, bits: Nat) -> List<&2, Nat>:
  match pad bits:
    case _ 0n:
      Nil{}
    case True{} 1n+bp:
      [Nat.mod(Nat.mul(acc, pow2_small(Nat.sub(5n, 1n+bp))), r32())]
    case False{} 1n+_:
      Nil{}

def convert_bits_8_to_5_drain2(
  g1: Nat, +acc2: Nat, +rem1: Nat, two: Bool
) -> BitStep:
  match two:
    case False{}:
      BStep{[g1], acc2, rem1}
    case True{}:
      +rem2 = Nat.sub(rem1, 5n)
      +sh2 = pow2_small(rem2)
      g2 = Nat.mod(Nat.div(acc2, sh2), r32())
      acc3 = Nat.mod(acc2, sh2)
      BStep{[g1, g2], acc3, rem2}

def convert_bits_8_to_5_one(b: Nat, acc: Nat, bits: Nat) -> BitStep:
  +acc1 = Nat.add(Nat.mul(acc, r256()), b)
  +rem1 = Nat.add(bits, 3n)
  +sh1 = pow2_small(rem1)
  g1 = Nat.mod(Nat.div(acc1, sh1), r32())
  acc2 = Nat.mod(acc1, sh1)
  convert_bits_8_to_5_drain2(g1, acc2, rem1, Nat.is_ge(rem1, 5n))

def convert_bits_8_to_5_go(xs: List<&2, Nat>, pad: Bool, acc: Nat, bits: Nat) -> List<&2, Nat>:
  match xs:
    case Nil{}:
      convert_bits_8_to_5_tail(pad, acc, bits)
    case b <> rest:
      +st = convert_bits_8_to_5_one(b, acc, bits)
      List.append(&2, Nat, bstep_out(st), convert_bits_8_to_5_go(rest, pad, bstep_acc(st), bstep_bits(st)))

def convert_bits_5_to_8_tail(pad: Bool, acc: Nat, bits: Nat) -> List<&2, Nat>:
  match pad bits:
    case _ 0n:
      Nil{}
    case True{} 1n+bp:
      [Nat.mod(Nat.mul(acc, pow2_small(Nat.sub(8n, 1n+bp))), r256())]
    case False{} 1n+_:
      Nil{}

def convert_bits_5_to_8_drain(
  +acc1: Nat, +bits1: Nat, emit: Bool
) -> BitStep:
  match emit:
    case False{}:
      BStep{Nil{}, acc1, bits1}
    case True{}:
      +rem1 = Nat.sub(bits1, 8n)
      +sh1 = pow2_small(rem1)
      byte = Nat.mod(Nat.div(acc1, sh1), r256())
      acc2 = Nat.mod(acc1, sh1)
      BStep{[byte], acc2, rem1}

def convert_bits_5_to_8_one(g: Nat, acc: Nat, bits: Nat) -> BitStep:
  +acc1 = Nat.add(Nat.mul(acc, r32()), g)
  +bits1 = Nat.add(bits, 5n)
  convert_bits_5_to_8_drain(acc1, bits1, Nat.is_ge(bits1, 8n))

def convert_bits_5_to_8_go(xs: List<&2, Nat>, pad: Bool, acc: Nat, bits: Nat) -> List<&2, Nat>:
  match xs:
    case Nil{}:
      convert_bits_5_to_8_tail(pad, acc, bits)
    case g <> rest:
      +st = convert_bits_5_to_8_one(g, acc, bits)
      List.append(&2, Nat, bstep_out(st), convert_bits_5_to_8_go(rest, pad, bstep_acc(st), bstep_bits(st)))

def bech32_decode_pad() -> Bool:
  True{}

def bech32_encode_groups(bs: List<&2, Nat>) -> List<&2, Nat>:
  convert_bits_8_to_5_go(bs, True{}, 0n, 0n)

def bech32_decode_groups(gs: List<&2, Nat>) -> List<&2, Nat>:
  convert_bits_5_to_8_go(gs, bech32_decode_pad(), 0n, 0n)

# 5-byte (40-bit) blocks represent exact 10B ZTS (2 blocks) & 20B Address (4 blocks)
type Chunk5 is Data:
  C5{b0: Nat, b1: Nat, b2: Nat, b3: Nat, b4: Nat}

def chunk5_valid(c: Chunk5) -> Bool:
  match c:
    case C5{b0, b1, b2, b3, b4}:
      Bool.and(Nat.is_lt(b0, r256()),
        Bool.and(Nat.is_lt(b1, r256()),
          Bool.and(Nat.is_lt(b2, r256()),
            Bool.and(Nat.is_lt(b3, r256()), Nat.is_lt(b4, r256())))))

def chunks5_valid(cs: List<&2, Chunk5>) -> Bool:
  match cs:
    case Nil{}:
      True{}
    case c <> rest:
      Bool.and(chunk5_valid(c), chunks5_valid(rest))

def flatten_chunks5(cs: List<&2, Chunk5>) -> List<&2, Nat>:
  match cs:
    case Nil{}:
      Nil{}
    case C5{b0, b1, b2, b3, b4} <> rest:
      b0 <> b1 <> b2 <> b3 <> b4 <> flatten_chunks5(rest)

type Group8 is Data:
  G8{g0: Nat, g1: Nat, g2: Nat, g3: Nat, g4: Nat, g5: Nat, g6: Nat, g7: Nat}

def flatten_groups8(gs: List<&2, Group8>) -> List<&2, Nat>:
  match gs:
    case Nil{}:
      Nil{}
    case G8{g0, g1, g2, g3, g4, g5, g6, g7} <> rest:
      g0 <> g1 <> g2 <> g3 <> g4 <> g5 <> g6 <> g7 <> flatten_groups8(rest)

# =============================================================================
# 5. Zenon Binary ABI (Aliasing Guard, Strict Bool, Repack, Trailing, T[N])
# =============================================================================

# 5.1 Issue #269 Dynamic Aliasing Budget Guard
type DynElem is Data:
  DE{offset: Nat, len: Nat}

def abi_budget_check(buf_len: Nat, decoded: Nat, elem_len: Nat) -> Bool:
  Nat.is_le(elem_len, Nat.sub(buf_len, decoded))

def abi_next_decoded(decoded: Nat, elem_len: Nat) -> Nat:
  Nat.add(decoded, elem_len)

def abi_check_dynamic_go(elems: List<&2, DynElem>, +buf_len: Nat, +decoded: Nat) -> Bool:
  match elems:
    case Nil{}:
      True{}
    case DE{offset, +len} <> rest:
      in_bounds = Nat.is_le(Nat.add(offset, len), buf_len)
      in_budget = abi_budget_check(buf_len, decoded, len)
      Bool.and(Bool.and(in_bounds, in_budget),
        abi_check_dynamic_go(rest, buf_len, abi_next_decoded(decoded, len)))

def abi_check_dynamic_elements(buf_len: Nat, elems: List<&2, DynElem>) -> Bool:
  abi_check_dynamic_go(elems, buf_len, 0n)

def sum_elem_lens(elems: List<&2, DynElem>) -> Nat:
  match elems:
    case Nil{}:
      0n
    case DE{_, len} <> rest:
      Nat.add(len, sum_elem_lens(rest))

def all_elems_in_bounds(elems: List<&2, DynElem>, +buf_len: Nat) -> Bool:
  match elems:
    case Nil{}:
      True{}
    case DE{offset, len} <> rest:
      Bool.and(Nat.is_le(Nat.add(offset, len), buf_len), all_elems_in_bounds(rest, buf_len))

def disjoint_layout(elems: List<&2, DynElem>, +cursor: Nat, +buf_len: Nat) -> Bool:
  match elems:
    case Nil{}:
      Nat.is_le(cursor, buf_len)
    case DE{+offset, +len} <> rest:
      +end = Nat.add(offset, len)
      Bool.and(Nat.is_le(cursor, offset),
        Bool.and(Nat.is_le(end, buf_len), disjoint_layout(rest, end, buf_len)))

# 5.2 Strict Boolean Padding (Quirk 3)
type AbiWord is Data:
  Word{hi: List<&2, Nat>, lo: Nat}

def all_zero(bs: List<&2, Nat>) -> Bool:
  match bs:
    case Nil{}:
      True{}
    case Con{0n, rest}:
      all_zero(rest)
    case Con{1n+_, _}:
      False{}

def abi_bool_hi_ok(hi: List<&2, Nat>) -> Bool:
  all_zero(hi)

def abi_decode_bool_go(hi_ok: Bool, lo: Nat) -> Maybe<&2, Bool>:
  match hi_ok lo:
    case True{} 0n:
      Some{False{}}
    case True{} 1n:
      Some{True{}}
    case _ _:
      None{}

def abi_decode_bool(w: AbiWord) -> Maybe<&2, Bool>:
  match w:
    case Word{hi, lo}:
      abi_decode_bool_go(abi_bool_hi_ok(hi), lo)

# 5.3 Canonical ABI Pack / Unpack / Repack & Trailing-Bytes Check (PL-8 / PR #339)
type BytesSplit is Data:
  Split{head: List<&2, Nat>, tail: List<&2, Nat>}

def split_at_cons(h: Nat, r: Maybe<&2, BytesSplit>) -> Maybe<&2, BytesSplit>:
  match r:
    case None{}:
      None{}
    case Some{Split{hd, tl}}:
      Some{Split{h <> hd, tl}}

def split_at(n: Nat, xs: List<&2, Nat>) -> Maybe<&2, BytesSplit>:
  match n xs:
    case 0n ys:
      Some{Split{Nil{}, ys}}
    case 1n+_ Nil{}:
      None{}
    case 1n+np h <> t:
      split_at_cons(h, split_at(np, t))

type AbiTy is Data:
  TBool{}
  TByte{}
  TBytes{}

type AbiArg is Data:
  ArgBool{b: Bool}
  ArgByte{v: Nat}
  ArgBytes{bs: List<&2, Nat>}

def schema_of(args: List<&2, AbiArg>) -> List<&2, AbiTy>:
  match args:
    case Nil{}:
      Nil{}
    case ArgBool{_} <> rest:
      TBool{} <> schema_of(rest)
    case ArgByte{_} <> rest:
      TByte{} <> schema_of(rest)
    case ArgBytes{_} <> rest:
      TBytes{} <> schema_of(rest)

def zero_pad31() -> List<&2, Nat>:
  List.replicate(Nat, 31n, 0n)

def pack_word(lo: Nat) -> List<&2, Nat>:
  List.append(&2, Nat, zero_pad31(), [lo])

def abi_pack_arg(arg: AbiArg) -> List<&2, Nat>:
  match arg:
    case ArgBool{False{}}:
      pack_word(0n)
    case ArgBool{True{}}:
      pack_word(1n)
    case ArgByte{v}:
      pack_word(v)
    case ArgBytes{+bs}:
      List.append(&2, Nat, pack_word(List.length(&2, Nat, bs)), bs)

def abi_pack_args(args: List<&2, AbiArg>) -> List<&2, Nat>:
  match args:
    case Nil{}:
      Nil{}
    case a <> rest:
      List.append(&2, Nat, abi_pack_arg(a), abi_pack_args(rest))

type UnpackOne is Data:
  UOne{arg: AbiArg, rest: List<&2, Nat>}

def unpack_word_split(sp: Maybe<&2, BytesSplit>) -> Maybe<&2, AbiWord>:
  match sp:
    case None{}:
      None{}
    case Some{Split{hi, Con{lo, Nil{}}}}:
      Some{Word{hi, lo}}
    case Some{Split{_, _}}:
      None{}

def unpack_bool_dec(mb: Maybe<&2, Bool>, rest: List<&2, Nat>) -> Maybe<&2, UnpackOne>:
  match mb:
    case None{}:
      None{}
    case Some{b}:
      Some{UOne{ArgBool{b}, rest}}

def unpack_bool_fin(mw: Maybe<&2, AbiWord>, rest: List<&2, Nat>) -> Maybe<&2, UnpackOne>:
  match mw:
    case None{}:
      None{}
    case Some{w}:
      unpack_bool_dec(abi_decode_bool(w), rest)

def unpack_bool_step(sp: Maybe<&2, BytesSplit>) -> Maybe<&2, UnpackOne>:
  match sp:
    case None{}:
      None{}
    case Some{Split{wbytes, rest}}:
      unpack_bool_fin(unpack_word_split(split_at(31n, wbytes)), rest)

def unpack_byte_fin(mw: Maybe<&2, AbiWord>, rest: List<&2, Nat>) -> Maybe<&2, UnpackOne>:
  match mw:
    case None{}:
      None{}
    case Some{Word{_, lo}}:
      Some{UOne{ArgByte{lo}, rest}}

def unpack_byte_step(sp: Maybe<&2, BytesSplit>) -> Maybe<&2, UnpackOne>:
  match sp:
    case None{}:
      None{}
    case Some{Split{wbytes, rest}}:
      unpack_byte_fin(unpack_word_split(split_at(31n, wbytes)), rest)

def unpack_bytes_payload(sp: Maybe<&2, BytesSplit>) -> Maybe<&2, UnpackOne>:
  match sp:
    case None{}:
      None{}
    case Some{Split{bs, rest}}:
      Some{UOne{ArgBytes{bs}, rest}}

def unpack_bytes_fin(mw: Maybe<&2, AbiWord>, rest: List<&2, Nat>) -> Maybe<&2, UnpackOne>:
  match mw:
    case None{}:
      None{}
    case Some{Word{_, len}}:
      unpack_bytes_payload(split_at(len, rest))

def unpack_bytes_step(sp: Maybe<&2, BytesSplit>) -> Maybe<&2, UnpackOne>:
  match sp:
    case None{}:
      None{}
    case Some{Split{wbytes, rest}}:
      unpack_bytes_fin(unpack_word_split(split_at(31n, wbytes)), rest)

def abi_unpack_one(ty: AbiTy, data: List<&2, Nat>) -> Maybe<&2, UnpackOne>:
  match ty:
    case TBool{}:
      unpack_bool_step(split_at(32n, data))
    case TByte{}:
      unpack_byte_step(split_at(32n, data))
    case TBytes{}:
      unpack_bytes_step(split_at(32n, data))

def unpack_args_cons(a: AbiArg, mr: Maybe<&2, List<&2, AbiArg>>) -> Maybe<&2, List<&2, AbiArg>>:
  match mr:
    case None{}:
      None{}
    case Some{as}:
      Some{a <> as}

def unpack_args_bind(
  m1: Maybe<&2, UnpackOne>,
  k: List<&2, Nat> -> Maybe<&2, List<&2, AbiArg>>
) -> Maybe<&2, List<&2, AbiArg>>:
  match m1:
    case None{}:
      None{}
    case Some{UOne{a, rest}}:
      unpack_args_cons(a, k(rest))

def abi_unpack_args(tys: List<&2, AbiTy>, data: List<&2, Nat>) -> Maybe<&2, List<&2, AbiArg>>:
  match tys:
    case Nil{}:
      Some{Nil{}}
    case t <> ts:
      unpack_args_bind(abi_unpack_one(t, data), rest => abi_unpack_args(ts, rest))

def abi_repack_fin(ma: Maybe<&2, List<&2, AbiArg>>) -> Maybe<&2, List<&2, Nat>>:
  match ma:
    case None{}:
      None{}
    case Some{args}:
      Some{abi_pack_args(args)}

def abi_repack(tys: List<&2, AbiTy>, payload: List<&2, Nat>) -> Maybe<&2, List<&2, Nat>>:
  abi_repack_fin(abi_unpack_args(tys, payload))

def abi_trailing_len_ok(repacked_len: Nat, raw_len: Nat) -> Bool:
  Nat.is_eq(Nat.add(repacked_len, 4n), raw_len)

def abi_trailing_fin(raw_len: Nat, mr: Maybe<&2, List<&2, Nat>>) -> Bool:
  match mr:
    case None{}:
      False{}
    case Some{repacked}:
      abi_trailing_len_ok(List.length(&2, Nat, repacked), raw_len)

def abi_trailing_after_sel(tys: List<&2, AbiTy>, raw_len: Nat, sp: Maybe<&2, BytesSplit>) -> Bool:
  match sp:
    case None{}:
      False{}
    case Some{Split{_, payload}}:
      abi_trailing_fin(raw_len, abi_repack(tys, payload))

def abi_check_no_trailing_bytes(tys: List<&2, AbiTy>, +raw: List<&2, Nat>) -> Bool:
  abi_trailing_after_sel(tys, List.length(&2, Nat, raw), split_at(4n, raw))

# 5.4 Zenon Fixed Array T[N] of Dynamic Elements (Quirk 1: no outer offset)
def abi_fixed_dyn_array_has_outer_offset() -> Bool:
  False{}

def abi_padded32(n: Nat) -> Nat:
  Nat.mul(32n, Arith.ceil_div(n, 32n))

def abi_dyn_offsets_go(elems: List<&2, List<&2, Nat>>, +cursor: Nat) -> List<&2, Nat>:
  match elems:
    case Nil{}:
      Nil{}
    case e <> rest:
      cursor <> abi_dyn_offsets_go(rest, Nat.add(cursor, Nat.add(32n, abi_padded32(List.length(&2, Nat, e)))))

def abi_pack_fixed_dyn_array_head_wrap(offsets: List<&2, Nat>, add_outer: Bool) -> List<&2, Nat>:
  match add_outer:
    case False{}:
      offsets
    case True{}:
      32n <> offsets

def abi_pack_fixed_dyn_array_head(+elems: List<&2, List<&2, Nat>>) -> List<&2, Nat>:
  offsets = abi_dyn_offsets_go(elems, Nat.mul(32n, List.length(&2, List<&2, Nat>, elems)))
  abi_pack_fixed_dyn_array_head_wrap(offsets, abi_fixed_dyn_array_has_outer_offset())

# =============================================================================
# 6. JSON MaxAmountDigits = 77
# =============================================================================

def max_amount_digits() -> Nat:
  77n

def amount_digits_valid(+n: Nat) -> Bool:
  Bool.and(Nat.is_gt(n, 0n), Nat.is_le(n, max_amount_digits()))
