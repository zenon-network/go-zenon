import Base
import ../common/arith.bend as Arith
import ./model.bend as M

# Phase 0 Formal Laws (15 non-vacuous universal laws matching spec/09-BEND-FORMAL-VERIFICATION.md §3.1).
# Every claim here is open and must be constructively proven in PROOF.bend
# (zero @unsafe, zero ?TODO, passing both --check-only and Lean 4.34.0 --verdict).

# Law 1: Euclidean division identity q*b + r == a and strict remainder bound r < b for all b >= 1.
law divmod_euclid_exact:
  for +a: Nat
  for +bp: Nat
  {Nat.add(Nat.mul(Pair.fst(Nat, Nat, M.model_divmod(a, 1n+bp)), 1n+bp),
           Pair.snd(Nat, Nat, M.model_divmod(a, 1n+bp))) == a : Nat}
  & {Nat.is_lt(Pair.snd(Nat, Nat, M.model_divmod(a, 1n+bp)), 1n+bp) == True{} : Bool}

# Law 2: For all a = 1+p > 0 and b = 1+bp > 0:
#   when b | a, FloorDiv(-a, b) == TruncDiv(-a, b);
#   when b does not divide a, FloorDiv(-a, b) == TruncDiv(-a, b) - 1.
law trunc_vs_floor_negative_exact:
  for +p: Nat
  for +bp: Nat
  {M.model_floor_div(Arith.Neg{p}, 1n+bp) == M.expected_neg_floor_from_trunc(p, bp) : Arith.Int}

# Law 3: Multi-limb addition carry > 0 iff true sum >= B^4, and when add does not overflow,
# subtracting b recovers SubOut{a, 0n} limb-for-limb with zero borrow.
law u256_add_overflow_and_cancel:
  for +bm: Nat
  for +a: M.U256
  for +b: M.U256
  for ha: {M.u256_valid(1n+bm, a) == True{} : Bool}
  for hb: {M.u256_valid(1n+bm, b) == True{} : Bool}
  {Nat.is_gt(M.add_res_carry(M.u256_add(1n+bm, a, b)), 0n) ==
   Nat.is_le(M.u256_radix4(1n+bm), Nat.add(M.u256_val(1n+bm, a), M.u256_val(1n+bm, b))) : Bool}
  & ({M.add_res_carry(M.u256_add(1n+bm, a, b)) == 0n : Nat} ->
     {M.u256_sub(1n+bm, M.add_res_val(M.u256_add(1n+bm, a, b)), b) == M.SubOut{a, 0n} : M.SubRes})

# Law 4: Multi-limb subtraction borrow > 0 iff val(a) < val(b), and when sub does not underflow,
# adding b recovers AddOut{a, 0n} limb-for-limb with zero carry.
law u256_underflow_detected:
  for +bm: Nat
  for +a: M.U256
  for +b: M.U256
  for ha: {M.u256_valid(1n+bm, a) == True{} : Bool}
  for hb: {M.u256_valid(1n+bm, b) == True{} : Bool}
  {Nat.is_gt(M.sub_res_borrow(M.u256_sub(1n+bm, a, b)), 0n) ==
   Nat.is_lt(M.u256_val(1n+bm, a), M.u256_val(1n+bm, b)) : Bool}
  & ({M.sub_res_borrow(M.u256_sub(1n+bm, a, b)) == 0n : Nat} ->
     {M.u256_add(1n+bm, M.sub_res_val(M.u256_sub(1n+bm, a, b)), b) == M.AddOut{a, 0n} : M.AddRes})

# Law 5: Fixed-width big-endian (Bytes32) canonical round-trip in both directions and exact length.
law bytes32_roundtrip_canonical:
  for +rm: Nat
  for +bs: List<&2, Nat>
  for +k: Nat
  for +n: Nat
  ({M.all_lt(bs, 1n+rm) == True{} : Bool} ->
   {M.to_bytes_be(List.length(&2, Nat, bs), 1n+rm, M.from_bytes_be(1n+rm, bs)) == bs : List<&2, Nat>})
  & {List.length(&2, Nat, M.to_bytes_be(k, 1n+rm, n)) == k : Nat}
  & ({Nat.is_lt(n, Nat.pow(1n+rm, k)) == True{} : Bool} ->
     {M.from_bytes_be(1n+rm, M.to_bytes_be(k, 1n+rm, n)) == n : Nat})

# Law 6: ToMinimalBytes never emits a leading 0x00 byte, preserves the value of the
# fixed-width encoding (and therefore the original n whenever n < radix^k), and
# encodes 0 as the empty slice Nil{} (never [0x00]).
law minimal_bytes_canonical:
  for +k: Nat
  for +rm: Nat
  for +n: Nat
  {M.has_no_leading_zero(M.to_minimal_bytes(k, 1n+rm, n)) == True{} : Bool}
  & {M.from_bytes_be(1n+rm, M.to_minimal_bytes(k, 1n+rm, n)) ==
     M.from_bytes_be(1n+rm, M.to_bytes_be(k, 1n+rm, n)) : Nat}
  & {M.to_minimal_bytes(k, 1n+rm, 0n) == Nil{} : List<&2, Nat>}

# Law 7: Bech32 ConvertBits 8->5->8 round-trips losslessly on all 5-byte-aligned payloads
# (including all 20-byte Addresses [4 chunks] and all 10-byte ZTS values [2 chunks]).
law bech32_convert_bits_5_8_roundtrip:
  for +cs: List<&2, M.Chunk5>
  for hv: {M.chunks5_valid(cs) == True{} : Bool}
  {M.bech32_decode_groups(M.bech32_encode_groups(M.flatten_chunks5(cs))) ==
   M.flatten_chunks5(cs) : List<&2, Nat>}

# Law 8: Under Zenon's mandatory pad=True decoding, any extra 5-bit group (even 0) appended
# to an 8-group-aligned payload (16 groups for ZTS, 32 groups for Address) increases output length by 1.
law bech32_pad_true_extra_group_lengthens:
  for +gs: List<&2, M.Group8>
  for +extra: Nat
  {List.length(&2, Nat, M.bech32_decode_groups(List.append(&2, Nat, M.flatten_groups8(gs), [extra]))) ==
   1n+List.length(&2, Nat, M.bech32_decode_groups(M.flatten_groups8(gs))) : Nat}

# Law 9: Issue #269 dynamic aliasing guard exact characterization:
# accepts iff every element is individually in bounds AND cumulative decoded lengths <= buf_len
# (refusing any over-budget aliased layout and accepting every disjoint in-bounds layout).
law abi_dynamic_elements_aliasing_guard:
  for +buf_len: Nat
  for +elems: List<&2, M.DynElem>
  {M.abi_check_dynamic_elements(buf_len, elems) ==
   Bool.and(M.all_elems_in_bounds(elems, buf_len), Nat.is_le(M.sum_elem_lens(elems), buf_len)) : Bool}
  & ({M.disjoint_layout(elems, 0n, buf_len) == True{} : Bool} ->
     {M.abi_check_dynamic_elements(buf_len, elems) == True{} : Bool})

# Law 10: PL-8 canonical repack idempotence: Pack(Unpack(Pack(args))) == Pack(args).
law abi_repack_idempotent:
  for +args: List<&2, M.AbiArg>
  {M.abi_repack(M.schema_of(args), M.abi_pack_args(args)) ==
   Some{M.abi_pack_args(args)} : Maybe<&2, List<&2, Nat>>}

# Law 11: Post-DP CheckNoTrailingBytes accepts canonical sel||pack(args) and rejects any 1+ trailing bytes.
law abi_trailing_bytes_detected:
  for +args: List<&2, M.AbiArg>
  for +s0: Nat
  for +s1: Nat
  for +s2: Nat
  for +s3: Nat
  for +b: Nat
  for +extra: List<&2, Nat>
  {M.abi_check_no_trailing_bytes(
     M.schema_of(args),
     List.append(&2, Nat, [s0, s1, s2, s3], M.abi_pack_args(args))) == True{} : Bool}
  & {M.abi_check_no_trailing_bytes(
       M.schema_of(args),
       List.append(&2, Nat, [s0, s1, s2, s3],
         List.append(&2, Nat, M.abi_pack_args(args), b <> extra))) == False{} : Bool}

# Law 12: Strict boolean decoding refuses any ABI word with a non-zero byte in upper bytes 0..30.
law abi_strict_bool_refuses_dirty_pad:
  for +hi: List<&2, Nat>
  for +lo: Nat
  for hdirty: {M.all_zero(hi) == False{} : Bool}
  {M.abi_decode_bool(M.Word{hi, lo}) == None{} : Maybe<&2, Bool>}

# Law 13: Zenon T[N] of dynamic elements emits N inline offset words starting at 32*N with NO outer offset word.
law abi_array_dynamic_no_outer_offset:
  for +e0: List<&2, Nat>
  for +rest: List<&2, List<&2, Nat>>
  {List.length(&2, Nat, M.abi_pack_fixed_dyn_array_head(e0 <> rest)) ==
   1n+List.length(&2, List<&2, Nat>, rest) : Nat}
  & {List.head(&2, Nat, M.abi_pack_fixed_dyn_array_head(e0 <> rest)) ==
     Some{Nat.mul(32n, 1n+List.length(&2, List<&2, Nat>, rest))} : Maybe<&2, Nat>}

# Law 14: Universal multi-limb multiplication exactness & high-limb overflow detection.
law u256_mul_exact_and_overflow:
  for +bm: Nat
  for +a: M.U256
  for +b: M.U256
  {M.mul_res_overflow(M.u256_mul(1n+bm, a, b)) ==
   Nat.is_le(M.u256_radix4(1n+bm), Nat.mul(M.u256_val(1n+bm, a), M.u256_val(1n+bm, b))) : Bool}
  & ({M.mul_res_overflow(M.u256_mul(1n+bm, a, b)) == False{} : Bool} ->
     {M.u256_val(1n+bm, M.mul_res_val(M.u256_mul(1n+bm, a, b))) ==
      Nat.mul(M.u256_val(1n+bm, a), M.u256_val(1n+bm, b)) : Nat})

# Law 15: Universal JSON MaxAmountDigits=77 cap (accepts 1..77, rejects >=78).
law amount_decimal_cap_enforced:
  for +k: Nat
  for +extra: Nat
  ({Nat.is_lt(k, 77n) == True{} : Bool} -> {M.amount_digits_valid(1n+k) == True{} : Bool})
  & {M.amount_digits_valid(Nat.add(78n, extra)) == False{} : Bool}
