import Base
import ../common/arith.bend as Arith

# Phase 7 formal model (`selector_rpc`):
#  1. Pillar `ContentSelector` (spec/08 §2.3, spec/09 §3.8):
#     - Phase 1 embedded contracts strictly precede Phase 2 user blocks.
#     - Atomic `[ContractSend..., ContractReceive]` batches (all-or-nothing,
#       never splitting descendants from parent).
#     - `skippedAddresses` height contiguity (skipping height h of address A
#       refuses all subsequent blocks of A while continuing other addresses).
#     - All 5 momentum budgets: MaxWire, MaxProto, MaxUserPlasma,
#       MaxContractBlocks, MaxAccountBlocks.
#     - Intentional tie-breaker polarity: ContentSelector strictly prefers
#       LARGER hash (`>`) vs AccountPool strictly preferring SMALLER hash (`<`).
#  2. JSON-RPC 2.0 admission & limits (spec/08 §3.1, spec/09 §3.8):
#     - Batch response byte cap (`25,000,000` B) with sticky `-32003` tail truncation.
#     - Batch call count cap (`1..1,000`, `-32600` on 0 or > cap).
#     - HTTP concurrency gate (`256` max concurrent, `503` + `-32005` at/above cap).
#     - WebSocket subscription caps (`64`/conn, `4,096`/global).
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

def nat_list_mem(xs: List<&2, Nat>, +target: Nat) -> Bool:
  match xs:
    case Nil{}:
      False{}
    case x <> rest:
      Bool.or(Nat.is_eq(x, target), nat_list_mem(rest, target))

def sum_nat_list(xs: List<&2, Nat>) -> Nat:
  match xs:
    case Nil{}:
      0n
    case x <> rest:
      Nat.add(x, sum_nat_list(rest))

# =============================================================================
# 1. ContentSelector: Budgets, Entries, Contract Batches, Users & Polarity
# =============================================================================

type Budgets is Data:
  Budg{
    max_wire: Nat,
    max_proto: Nat,
    max_user_plasma: Nat,
    max_contract_blocks: Nat,
    max_account_blocks: Nat
  }

type Usage is Data:
  Use{
    wire: Nat,
    proto: Nat,
    user_plasma: Nat,
    contract_blocks: Nat,
    account_blocks: Nat
  }

def use_wire(u: Usage) -> Nat:
  match u:
    case Use{w, _, _, _, _}:
      w

def use_proto(u: Usage) -> Nat:
  match u:
    case Use{_, p, _, _, _}:
      p

def use_user_plasma(u: Usage) -> Nat:
  match u:
    case Use{_, _, pl, _, _}:
      pl

def use_contract_blocks(u: Usage) -> Nat:
  match u:
    case Use{_, _, _, cb, _}:
      cb

def use_account_blocks(u: Usage) -> Nat:
  match u:
    case Use{_, _, _, _, ab}:
      ab

def budg_max_wire(b: Budgets) -> Nat:
  match b:
    case Budg{w, _, _, _, _}:
      w

def budg_max_proto(b: Budgets) -> Nat:
  match b:
    case Budg{_, p, _, _, _}:
      p

def budg_max_user_plasma(b: Budgets) -> Nat:
  match b:
    case Budg{_, _, pl, _, _}:
      pl

def budg_max_contract_blocks(b: Budgets) -> Nat:
  match b:
    case Budg{_, _, _, cb, _}:
      cb

def budg_max_account_blocks(b: Budgets) -> Nat:
  match b:
    case Budg{_, _, _, _, ab}:
      ab

def zero_usage() -> Usage:
  Use{0n, 0n, 0n, 0n, 0n}

def usage_add(a: Usage, b: Usage) -> Usage:
  match a b:
    case Use{w1, p1, pl1, cb1, ab1} Use{w2, p2, pl2, cb2, ab2}:
      Use{
        Nat.add(w1, w2),
        Nat.add(p1, p2),
        Nat.add(pl1, pl2),
        Nat.add(cb1, cb2),
        Nat.add(ab1, ab2)}

def usage_eq(a: Usage, b: Usage) -> Bool:
  match a b:
    case Use{w1, p1, pl1, cb1, ab1} Use{w2, p2, pl2, cb2, ab2}:
      Bool.and(Nat.is_eq(w1, w2),
        Bool.and(Nat.is_eq(p1, p2),
          Bool.and(Nat.is_eq(pl1, pl2),
            Bool.and(Nat.is_eq(cb1, cb2), Nat.is_eq(ab1, ab2)))))

def usage_within_wire(u: Usage, b: Budgets) -> Bool:
  Nat.is_le(use_wire(u), budg_max_wire(b))

def usage_within_proto(u: Usage, b: Budgets) -> Bool:
  Nat.is_le(use_proto(u), budg_max_proto(b))

def usage_within_plasma(u: Usage, b: Budgets) -> Bool:
  Nat.is_le(use_user_plasma(u), budg_max_user_plasma(b))

def usage_within_contract_cnt(u: Usage, b: Budgets) -> Bool:
  Nat.is_le(use_contract_blocks(u), budg_max_contract_blocks(b))

def usage_within_account_cnt(u: Usage, b: Budgets) -> Bool:
  Nat.is_le(use_account_blocks(u), budg_max_account_blocks(b))

# Mutant hooks for budget enforcement.
def check_wire_budget(u: Usage, b: Budgets) -> Bool:
  usage_within_wire(u, b)

def check_plasma_budget(u: Usage, b: Budgets) -> Bool:
  usage_within_plasma(u, b)

def usage_fits(+u: Usage, +b: Budgets) -> Bool:
  Bool.and(check_wire_budget(u, b),
    Bool.and(usage_within_proto(u, b),
      Bool.and(check_plasma_budget(u, b),
        Bool.and(usage_within_contract_cnt(u, b),
          usage_within_account_cnt(u, b)))))

# --- Selected Entries & Phase Ordering ---

type BlockKind is Data:
  KindContract{}
  KindUser{}

def kind_is_contract(k: BlockKind) -> Bool:
  match k:
    case KindContract{}:
      True{}
    case KindUser{}:
      False{}

type SelectedEntry is Data:
  SEntry{
    kind: BlockKind,
    addr: Nat,
    height: Nat,
    batch_id: Nat,
    wire: Nat,
    proto: Nat,
    plasma: Nat
  }

def entry_append(xs: List<&2, SelectedEntry>, ys: List<&2, SelectedEntry>) -> List<&2, SelectedEntry>:
  match xs:
    case Nil{}:
      ys
    case x <> rest:
      x <> entry_append(rest, ys)

def all_contracts(xs: List<&2, SelectedEntry>) -> Bool:
  match xs:
    case Nil{}:
      True{}
    case SEntry{KindContract{}, _, _, _, _, _, _} <> rest:
      all_contracts(rest)
    case SEntry{KindUser{}, _, _, _, _, _, _} <> _:
      False{}

def all_users(xs: List<&2, SelectedEntry>) -> Bool:
  match xs:
    case Nil{}:
      True{}
    case SEntry{KindUser{}, _, _, _, _, _, _} <> rest:
      all_users(rest)
    case SEntry{KindContract{}, _, _, _, _, _, _} <> _:
      False{}

def contracts_precede_users(xs: List<&2, SelectedEntry>) -> Bool:
  match xs:
    case Nil{}:
      True{}
    case SEntry{KindContract{}, _, _, _, _, _, _} <> rest:
      contracts_precede_users(rest)
    case SEntry{KindUser{}, _, _, _, _, _, _} <> rest:
      all_users(rest)

def entries_has_addr(xs: List<&2, SelectedEntry>, +target: Nat) -> Bool:
  match xs:
    case Nil{}:
      False{}
    case SEntry{_, a, _, _, _, _, _} <> rest:
      Bool.or(Nat.is_eq(a, target), entries_has_addr(rest, target))

def entries_all_batch_id(xs: List<&2, SelectedEntry>, +bid: Nat) -> Bool:
  match xs:
    case Nil{}:
      True{}
    case SEntry{k, _, _, id, _, _, _} <> rest:
      Bool.and(Bool.and(kind_is_contract(k), Nat.is_eq(id, bid)), entries_all_batch_id(rest, bid))

def entry_usage(e: SelectedEntry) -> Usage:
  match e:
    case SEntry{k, _, _, _, w, p, pl}:
      match k:
        case KindContract{}:
          Use{w, p, 0n, 1n, 1n}
        case KindUser{}:
          Use{w, p, pl, 0n, 1n}

def entries_usage(xs: List<&2, SelectedEntry>) -> Usage:
  match xs:
    case Nil{}:
      zero_usage()
    case e <> rest:
      usage_add(entry_usage(e), entries_usage(rest))

# --- Phase 1: Atomic Embedded Contract Batches (`[ContractSend..., ContractReceive]`) ---

type DescSpec is Data:
  DSpec{addr: Nat, height: Nat, wire: Nat, proto: Nat}

type ContractBatch is Data:
  CBatch{
    batch_id: Nat,
    parent_addr: Nat,
    parent_height: Nat,
    parent_wire: Nat,
    parent_proto: Nat,
    descs: List<&2, DescSpec>,
    valid: Bool
  }

def cb_id(cb: ContractBatch) -> Nat:
  match cb:
    case CBatch{bid, _, _, _, _, _, _}:
      bid

def cb_descs(cb: ContractBatch) -> List<&2, DescSpec>:
  match cb:
    case CBatch{_, _, _, _, _, ds, _}:
      ds

def descs_to_entries(ds: List<&2, DescSpec>, +bid: Nat) -> List<&2, SelectedEntry>:
  match ds:
    case Nil{}:
      Nil{}
    case DSpec{a, h, w, p} <> rest:
      SEntry{KindContract{}, a, h, bid, w, p, 0n} <> descs_to_entries(rest, bid)

def batch_to_entries(cb: ContractBatch) -> List<&2, SelectedEntry>:
  match cb:
    case CBatch{+bid, pa, ph, pw, pp, ds, _}:
      entry_append(descs_to_entries(ds, bid), [SEntry{KindContract{}, pa, ph, bid, pw, pp, 0n}])

def descs_usage(ds: List<&2, DescSpec>) -> Usage:
  match ds:
    case Nil{}:
      zero_usage()
    case DSpec{_, _, w, p} <> rest:
      usage_add(Use{w, p, 0n, 1n, 1n}, descs_usage(rest))

def batch_usage(cb: ContractBatch) -> Usage:
  match cb:
    case CBatch{_, _, _, pw, pp, ds, _}:
      usage_add(descs_usage(ds), Use{pw, pp, 0n, 1n, 1n})

# Mutant hook: atomic all-or-nothing contract batching.
def contract_batch_atomic_only() -> Bool:
  True{}

type SelectRes is Data:
  SRes{entries: List<&2, SelectedEntry>, usage: Usage, skipped: List<&2, Nat>}

def sel_entries(r: SelectRes) -> List<&2, SelectedEntry>:
  match r:
    case SRes{es, _, _}:
      es

def sel_usage(r: SelectRes) -> Usage:
  match r:
    case SRes{_, u, _}:
      u

def sel_skipped(r: SelectRes) -> List<&2, Nat>:
  match r:
    case SRes{_, _, sk}:
      sk

def record_skipped_addr(sk: List<&2, Nat>, addr: Nat) -> List<&2, Nat>:
  addr <> sk

def check_skipped_addr(sk: List<&2, Nat>, addr: Nat) -> Bool:
  nat_list_mem(sk, addr)

def apply_contract_batch_fallback(
  atomic: Bool,
  parent_ok: Bool,
  bid: Nat,
  +pa: Nat,
  ph: Nat,
  +pw: Nat,
  +pp: Nat,
  +u: Usage,
  +sk: List<&2, Nat>
) -> SelectRes:
  match atomic parent_ok:
    case True{} _:
      SRes{Nil{}, u, record_skipped_addr(sk, pa)}
    case False{} True{}:
      SRes{[SEntry{KindContract{}, pa, ph, bid, pw, pp, 0n}], usage_add(u, Use{pw, pp, 0n, 1n, 1n}), sk}
    case False{} False{}:
      SRes{Nil{}, u, record_skipped_addr(sk, pa)}

def apply_one_contract_batch_step(
  already_skipped: Bool,
  fits_all: Bool,
  +cb: ContractBatch,
  +u: Usage,
  +b: Budgets,
  +sk: List<&2, Nat>
) -> SelectRes:
  match already_skipped fits_all:
    case True{} _:
      SRes{Nil{}, u, sk}
    case False{} True{}:
      SRes{batch_to_entries(cb), usage_add(u, batch_usage(cb)), sk}
    case False{} False{}:
      match cb:
        case CBatch{bid, pa, ph, +pw, +pp, _, valid}:
          p_fits = Bool.and(valid, usage_fits(usage_add(u, Use{pw, pp, 0n, 1n, 1n}), b))
          apply_contract_batch_fallback(contract_batch_atomic_only(), p_fits, bid, pa, ph, pw, pp, u, sk)

def apply_one_contract_batch(+cb: ContractBatch, +u: Usage, +b: Budgets, +sk: List<&2, Nat>) -> SelectRes:
  match cb:
    case CBatch{bid, +pa, ph, pw, pp, ds, valid}:
      +cb_val = {CBatch{bid, pa, ph, pw, pp, ds, valid} : ContractBatch}
      already = check_skipped_addr(sk, pa)
      fits_all = Bool.and(valid, usage_fits(usage_add(u, batch_usage(cb_val)), b))
      apply_one_contract_batch_step(already, fits_all, cb_val, u, b, sk)

def join_phases(p1: SelectRes, p2: SelectRes) -> SelectRes:
  match p1 p2:
    case SRes{es1, _, _} SRes{es2, u2, sk2}:
      SRes{entry_append(es1, es2), u2, sk2}

def select_contracts(
  cbs: List<&2, ContractBatch>,
  u: Usage,
  +b: Budgets,
  sk: List<&2, Nat>
) -> SelectRes:
  match cbs:
    case Nil{}:
      SRes{Nil{}, u, sk}
    case cb <> rest:
      +step = apply_one_contract_batch(cb, u, b, sk)
      join_phases(step, select_contracts(rest, sel_usage(step), b, sel_skipped(step)))

# --- Phase 2: User Candidates, Tie-Breaker Polarity & Skipped Addresses ---

type UserCand is Data:
  UCand{
    addr: Nat,
    height: Nat,
    price: Nat,
    hash: Nat,
    wire: Nat,
    proto: Nat,
    plasma: Nat,
    valid: Bool
  }

def uc_addr(c: UserCand) -> Nat:
  match c:
    case UCand{a, _, _, _, _, _, _, _}:
      a

def uc_usage(c: UserCand) -> Usage:
  match c:
    case UCand{_, _, _, _, w, p, pl, _}:
      Use{w, p, pl, 0n, 1n}

# Intentional protocol polarity distinction (spec/08 §2.3, spec/09 §3.8):
#   ContentSelector prefers LARGER hash (`h_a > h_b`).
#   AccountPool prefers SMALLER hash (`h_a < h_b`).
def selector_hash_tiebreak(h_a: Nat, h_b: Nat) -> Bool:
  Nat.is_lt(h_b, h_a)

def pool_hash_tiebreak(h_a: Nat, h_b: Nat) -> Bool:
  Nat.is_lt(h_a, h_b)

def priority_by_cmp(c: Cmp, tie_win: Bool) -> Bool:
  match c:
    case GT{}:
      True{}
    case LT{}:
      False{}
    case EQ{}:
      tie_win

def selector_higher_priority(a: UserCand, b: UserCand) -> Bool:
  match a b:
    case UCand{_, _, pa, ha, _, _, _, _} UCand{_, _, pb, hb, _, _, _, _}:
      priority_by_cmp(Nat.cmp(pa, pb), selector_hash_tiebreak(ha, hb))

def pool_higher_priority(a: UserCand, b: UserCand) -> Bool:
  match a b:
    case UCand{_, _, pa, ha, _, _, _, _} UCand{_, _, pb, hb, _, _, _, _}:
      priority_by_cmp(Nat.cmp(pa, pb), pool_hash_tiebreak(ha, hb))

def insert_user_sorted_step(
  better: Bool,
  x: UserCand,
  h: UserCand,
  rest_sorted: List<&2, UserCand>,
  orig_tail: List<&2, UserCand>
) -> List<&2, UserCand>:
  match better:
    case True{}:
      x <> h <> orig_tail
    case False{}:
      h <> rest_sorted

def insert_user_sorted(+x: UserCand, xs: List<&2, UserCand>) -> List<&2, UserCand>:
  match xs:
    case Nil{}:
      x <> Nil{}
    case +h <> +t:
      insert_user_sorted_step(selector_higher_priority(x, h), x, h, insert_user_sorted(x, t), t)

def sort_user_cands(xs: List<&2, UserCand>) -> List<&2, UserCand>:
  match xs:
    case Nil{}:
      Nil{}
    case x <> rest:
      insert_user_sorted(x, sort_user_cands(rest))

def apply_one_user_step(
  already_skipped: Bool,
  fits: Bool,
  +addr: Nat,
  height: Nat,
  +wire: Nat,
  +proto: Nat,
  +plasma: Nat,
  +u: Usage,
  +sk: List<&2, Nat>
) -> SelectRes:
  match already_skipped fits:
    case True{} _:
      SRes{Nil{}, u, sk}
    case False{} True{}:
      SRes{[SEntry{KindUser{}, addr, height, 0n, wire, proto, plasma}], usage_add(u, Use{wire, proto, plasma, 0n, 1n}), sk}
    case False{} False{}:
      SRes{Nil{}, u, record_skipped_addr(sk, addr)}

def apply_one_user(uc: UserCand, +u: Usage, +b: Budgets, +sk: List<&2, Nat>) -> SelectRes:
  match uc:
    case UCand{+addr, height, _, _, +wire, +proto, +plasma, valid}:
      already = check_skipped_addr(sk, addr)
      fits = Bool.and(valid, usage_fits(usage_add(u, Use{wire, proto, plasma, 0n, 1n}), b))
      apply_one_user_step(already, fits, addr, height, wire, proto, plasma, u, sk)

def select_users(
  us: List<&2, UserCand>,
  u: Usage,
  +b: Budgets,
  sk: List<&2, Nat>
) -> SelectRes:
  match us:
    case Nil{}:
      SRes{Nil{}, u, sk}
    case uc <> rest:
      +step = apply_one_user(uc, u, b, sk)
      join_phases(step, select_users(rest, sel_usage(step), b, sel_skipped(step)))

# --- Combined Two-Phase ContentSelector ---

def selector_contracts_first() -> Bool:
  True{}

def select_momentum_order(
  contracts_first: Bool,
  contracts: List<&2, ContractBatch>,
  users: List<&2, UserCand>,
  base_u: Usage,
  +b: Budgets
) -> SelectRes:
  match contracts_first:
    case True{}:
      +p1 = select_contracts(contracts, base_u, b, Nil{})
      p2 = select_users(users, sel_usage(p1), b, sel_skipped(p1))
      join_phases(p1, p2)
    case False{}:
      +p1 = select_users(users, base_u, b, Nil{})
      p2 = select_contracts(contracts, sel_usage(p1), b, sel_skipped(p1))
      join_phases(p1, p2)

def select_momentum(
  contracts: List<&2, ContractBatch>,
  users: List<&2, UserCand>,
  base_u: Usage,
  b: Budgets
) -> SelectRes:
  select_momentum_order(selector_contracts_first(), contracts, users, base_u, b)

# =============================================================================
# 2. JSON-RPC 2.0 Admission: Batch Cap, Count Cap, HTTP Gate & WS Sub Caps
# =============================================================================

# --- 2A. Batch Response Byte Cap (`25,000,000` B -> sticky `-32003` tail) ---

type BatchItemRes is Data:
  BItemOk{size: Nat}
  BItemErr32003{}

def batch_ok_bytes(rs: List<&2, BatchItemRes>) -> Nat:
  match rs:
    case Nil{}:
      0n
    case BItemOk{sz} <> rest:
      Nat.add(sz, batch_ok_bytes(rest))
    case BItemErr32003{} <> rest:
      batch_ok_bytes(rest)

def batch_all_ok(rs: List<&2, BatchItemRes>) -> Bool:
  match rs:
    case Nil{}:
      True{}
    case BItemOk{_} <> rest:
      batch_all_ok(rest)
    case BItemErr32003{} <> _:
      False{}

def batch_all_32003(rs: List<&2, BatchItemRes>) -> Bool:
  match rs:
    case Nil{}:
      True{}
    case BItemErr32003{} <> rest:
      batch_all_32003(rest)
    case BItemOk{_} <> _:
      False{}

def batch_is_ok_then_32003_tail(rs: List<&2, BatchItemRes>) -> Bool:
  match rs:
    case Nil{}:
      True{}
    case BItemOk{_} <> rest:
      batch_is_ok_then_32003_tail(rest)
    case BItemErr32003{} <> rest:
      batch_all_32003(rest)

# Mutant hook: sticky tail truncation on batch response cap overflow.
def rpc_batch_truncate_tail() -> Bool:
  True{}

def rpc_pack_batch_branch(
  stick: Bool,
  fits: Bool,
  +sz: Nat,
  +used: Nat,
  cont: Nat -> Bool -> List<&2, BatchItemRes>
) -> List<&2, BatchItemRes>:
  match stick fits:
    case True{} _:
      BItemErr32003{} <> cont(used, True{})
    case False{} True{}:
      BItemOk{sz} <> cont(Nat.add(used, sz), False{})
    case False{} False{}:
      BItemErr32003{} <> cont(used, rpc_batch_truncate_tail())

def rpc_pack_batch_go(
  sizes: List<&2, Nat>,
  +used: Nat,
  +max_bytes: Nat,
  truncated: Bool
) -> List<&2, BatchItemRes>:
  match sizes:
    case Nil{}:
      Nil{}
    case +sz <> rest:
      fits = Nat.is_le(Nat.add(used, sz), max_bytes)
      rpc_pack_batch_branch(truncated, fits, sz, used, next_u => next_tr => rpc_pack_batch_go(rest, next_u, max_bytes, next_tr))

def rpc_pack_batch(sizes: List<&2, Nat>, max_bytes: Nat) -> List<&2, BatchItemRes>:
  rpc_pack_batch_go(sizes, 0n, max_bytes, False{})

# --- 2B. Batch Call Count Cap (`1..1,000`, `-32600`) ---

type RpcAdmStatus is Data:
  RpcOk{}
  RpcErr32600{}
  RpcErr32005{}
  RpcErrSubCap{}

def pick_rpc_status(c: Bool, t: RpcAdmStatus, f: RpcAdmStatus) -> RpcAdmStatus:
  match c:
    case True{}:
      t
    case False{}:
      f

def rpc_batch_count_le_cap(count: Nat, max_calls: Nat) -> Bool:
  Nat.is_le(count, max_calls)

def rpc_batch_count_check(+count: Nat, max_calls: Nat) -> RpcAdmStatus:
  pick_rpc_status(Bool.and(Nat.is_lt(0n, count), rpc_batch_count_le_cap(count, max_calls)), RpcOk{}, RpcErr32600{})

# --- 2C. HTTP Concurrency Gate (`256`, `503` + `-32005`) ---

type HttpCode is Data:
  Http200{}
  Http413{}
  Http429{}
  Http503{}

type GateRes is Data:
  GateAdmit{in_flight: Nat}
  GateBusy{code: HttpCode, err: RpcAdmStatus, in_flight: Nat}

def gate_in_flight(r: GateRes) -> Nat:
  match r:
    case GateAdmit{n}:
      n
    case GateBusy{_, _, n}:
      n

def gate_admitted(r: GateRes) -> Bool:
  match r:
    case GateAdmit{_}:
      True{}
    case GateBusy{_, _, _}:
      False{}

def http_max_concurrent() -> Nat:
  256n

def http_gate_check(in_flight: Nat, cap: Nat) -> Bool:
  Nat.is_lt(in_flight, cap)

def http_gate_admit_step(ok: Bool, in_flight: Nat) -> GateRes:
  match ok:
    case True{}:
      GateAdmit{1n+in_flight}
    case False{}:
      GateBusy{Http503{}, RpcErr32005{}, in_flight}

def http_gate_admit(+in_flight: Nat, cap: Nat) -> GateRes:
  http_gate_admit_step(http_gate_check(in_flight, cap), in_flight)

def http_gate_default(in_flight: Nat) -> GateRes:
  http_gate_admit(in_flight, http_max_concurrent())

def http_gate_release(in_flight: Nat) -> Nat:
  Nat.sub(in_flight, 1n)

# --- 2D. WebSocket Subscription Caps (`64`/conn, `4,096`/global) ---

type WsSubRes is Data:
  WsSubOk{conn_subs: Nat, global_subs: Nat}
  WsSubReject{conn_subs: Nat, global_subs: Nat}

def ws_sub_ok(r: WsSubRes) -> Bool:
  match r:
    case WsSubOk{_, _}:
      True{}
    case WsSubReject{_, _}:
      False{}

def ws_sub_conn(r: WsSubRes) -> Nat:
  match r:
    case WsSubOk{c, _}:
      c
    case WsSubReject{c, _}:
      c

def ws_sub_global(r: WsSubRes) -> Nat:
  match r:
    case WsSubOk{_, g}:
      g
    case WsSubReject{_, g}:
      g

def ws_max_subs_per_conn() -> Nat:
  64n

def ws_sub_check(conn_subs: Nat, global_subs: Nat, conn_cap: Nat, global_cap: Nat) -> Bool:
  Bool.and(Nat.is_lt(conn_subs, conn_cap), Nat.is_lt(global_subs, global_cap))

def ws_sub_admit_step(ok: Bool, conn_subs: Nat, global_subs: Nat) -> WsSubRes:
  match ok:
    case True{}:
      WsSubOk{1n+conn_subs, 1n+global_subs}
    case False{}:
      WsSubReject{conn_subs, global_subs}

def ws_sub_admit(+conn_subs: Nat, +global_subs: Nat, conn_cap: Nat, global_cap: Nat) -> WsSubRes:
  ws_sub_admit_step(ws_sub_check(conn_subs, global_subs, conn_cap, global_cap), conn_subs, global_subs)

# =============================================================================
# 3. End-to-End Concrete Verification Story
# =============================================================================

def rpc_status_is_ok(s: RpcAdmStatus) -> Bool:
  match s:
    case RpcOk{}:
      True{}
    case _:
      False{}

def story_selector_rpc() -> Bool:
  # 1. ContentSelector: Phase 1 atomic contract batch + Phase 2 user skip & polarity
  +b = {Budg{40n, 40n, 20n, 5n, 6n} : Budgets}
  cb1 = {CBatch{1n, 10n, 1n, 5n, 5n, [DSpec{11n, 1n, 5n, 5n}], True{}} : ContractBatch}
  cb_big = {CBatch{2n, 12n, 1n, 10n, 10n, [DSpec{13n, 1n, 25n, 25n}], True{}} : ContractBatch}
  u_bad = {UCand{20n, 1n, 10n, 5n, 4n, 4n, 4n, False{}} : UserCand}
  u_bad2 = {UCand{20n, 2n, 10n, 9n, 4n, 4n, 4n, True{}} : UserCand}
  u_ok = {UCand{21n, 1n, 10n, 8n, 4n, 4n, 4n, True{}} : UserCand}
  +sr = select_momentum([cb1, cb_big], [u_bad, u_bad2, u_ok], Use{2n, 0n, 0n, 0n, 0n}, b)
  +es = sel_entries(sr)
  s1 = Bool.and(
    Bool.and(contracts_precede_users(es), usage_fits(sel_usage(sr), b)),
    Bool.and(Nat.is_eq(List.length(&2, SelectedEntry, es), 3n),
      Bool.and(Bool.not(entries_has_addr(es, 20n)),
        Bool.and(entries_has_addr(es, 21n), Bool.not(entries_has_addr(es, 12n))))))

  # 2. Polarity: ContentSelector prefers larger hash (>), AccountPool prefers smaller hash (<)
  +c_lo = {UCand{1n, 1n, 5n, 3n, 1n, 1n, 1n, True{}} : UserCand}
  +c_hi = {UCand{2n, 1n, 5n, 7n, 1n, 1n, 1n, True{}} : UserCand}
  s2 = Bool.and(
    Bool.and(selector_higher_priority(c_hi, c_lo), Bool.not(selector_higher_priority(c_lo, c_hi))),
    Bool.and(pool_higher_priority(c_lo, c_hi), Bool.not(pool_higher_priority(c_hi, c_lo))))

  # 3. RPC batch cap truncation (-32003), count cap (-32600), HTTP gate (503/-32005), WS caps
  +br = rpc_pack_batch([10n, 12n, 2n], 15n)
  s3 = Bool.and(
    Bool.and(batch_is_ok_then_32003_tail(br), Nat.is_eq(batch_ok_bytes(br), 10n)),
    Bool.and(Bool.not(rpc_status_is_ok(rpc_batch_count_check(0n, 10n))),
      Bool.and(rpc_status_is_ok(rpc_batch_count_check(10n, 10n)),
        Bool.not(rpc_status_is_ok(rpc_batch_count_check(11n, 10n))))))

  s4 = Bool.and(
    Bool.and(gate_admitted(http_gate_admit(3n, 4n)), Bool.not(gate_admitted(http_gate_admit(4n, 4n)))),
    Bool.and(ws_sub_ok(ws_sub_admit(2n, 5n, 3n, 10n)),
      Bool.and(Bool.not(ws_sub_ok(ws_sub_admit(3n, 5n, 3n, 10n))),
        Bool.not(ws_sub_ok(ws_sub_admit(1n, 10n, 3n, 10n))))))

  Bool.and(s1, Bool.and(s2, Bool.and(s3, s4)))

# =============================================================================
# 4. Consensus Verifier & Descendant-Inclusive Momentum Work Helpers
# =============================================================================

def uc_valid(c: UserCand) -> Bool:
  match c:
    case UCand{_, _, _, _, _, _, _, v}:
      v

def uc_to_entry(c: UserCand) -> SelectedEntry:
  match c:
    case UCand{a, h, _, _, w, p, pl, _}:
      SEntry{KindUser{}, a, h, 0n, w, p, pl}

def kind_eq(a: BlockKind, b: BlockKind) -> Bool:
  match a b:
    case KindContract{} KindContract{}:
      True{}
    case KindUser{} KindUser{}:
      True{}
    case _ _:
      False{}

def entry_eq(a: SelectedEntry, b: SelectedEntry) -> Bool:
  match a b:
    case SEntry{k1, a1, h1, bid1, w1, p1, pl1} SEntry{k2, a2, h2, bid2, w2, p2, pl2}:
      Bool.and(kind_eq(k1, k2),
        Bool.and(Nat.is_eq(a1, a2),
          Bool.and(Nat.is_eq(h1, h2),
            Bool.and(Nat.is_eq(bid1, bid2),
              Bool.and(Nat.is_eq(w1, w2),
                Bool.and(Nat.is_eq(p1, p2), Nat.is_eq(pl1, pl2)))))))

def pick_maybe_entries(
  c: Bool,
  t: Maybe<&2, List<&2, SelectedEntry>>,
  f: Maybe<&2, List<&2, SelectedEntry>>
) -> Maybe<&2, List<&2, SelectedEntry>>:
  match c:
    case True{}:
      t
    case False{}:
      f

def strip_entries_prefix(
  pref: List<&2, SelectedEntry>,
  xs: List<&2, SelectedEntry>
) -> Maybe<&2, List<&2, SelectedEntry>>:
  match pref:
    case Nil{}:
      Some{xs}
    case p <> prest:
      match xs:
        case Nil{}:
          None{}
        case x <> xrest:
          pick_maybe_entries(entry_eq(p, x), strip_entries_prefix(prest, xrest), None{})

def take_contract_prefix(xs: List<&2, SelectedEntry>) -> List<&2, SelectedEntry>:
  match xs:
    case Nil{}:
      Nil{}
    case SEntry{KindContract{}, a, h, bid, w, p, pl} <> rest:
      SEntry{KindContract{}, a, h, bid, w, p, pl} <> take_contract_prefix(rest)
    case SEntry{KindUser{}, _, _, _, _, _, _} <> _:
      Nil{}

def drop_contract_prefix(xs: List<&2, SelectedEntry>) -> List<&2, SelectedEntry>:
  match xs:
    case Nil{}:
      Nil{}
    case SEntry{KindContract{}, _, _, _, _, _, _} <> rest:
      drop_contract_prefix(rest)
    case SEntry{KindUser{}, a, h, bid, w, p, pl} <> rest:
      SEntry{KindUser{}, a, h, bid, w, p, pl} <> rest

def entries_eq(xs: List<&2, SelectedEntry>, ys: List<&2, SelectedEntry>) -> Bool:
  match xs ys:
    case Nil{} Nil{}:
      True{}
    case x <> xrest y <> yrest:
      Bool.and(entry_eq(x, y), entries_eq(xrest, yrest))
    case _ _:
      False{}

def bool_list_head(xs: List<&2, Bool>) -> Bool:
  match xs:
    case Nil{}:
      False{}
    case b <> _:
      b

def bool_list_tail(xs: List<&2, Bool>) -> List<&2, Bool>:
  match xs:
    case Nil{}:
      Nil{}
    case _ <> rest:
      rest

def cb_match_shift(
  pref: List<&2, SelectedEntry>,
  es: List<&2, SelectedEntry>,
  row: List<&2, Bool>
) -> Bool:
  match pref:
    case Nil{}:
      bool_list_head(row)
    case p <> prest:
      match es row:
        case x <> xrest _ <> rrest:
          Bool.and(entry_eq(p, x), cb_match_shift(prest, xrest, rrest))
        case _ _:
          False{}

def cb_dp_base(es: List<&2, SelectedEntry>) -> List<&2, Bool>:
  match es:
    case Nil{}:
      [True{}]
    case _ <> rest:
      False{} <> cb_dp_base(rest)

def cb_dp_row(
  +cb_es: List<&2, SelectedEntry>,
  suf: List<&2, SelectedEntry>,
  next_row: List<&2, Bool>
) -> List<&2, Bool>:
  match suf next_row:
    case Nil{} +b <> brest:
      [Bool.or(cb_match_shift(cb_es, Nil{}, b <> brest), b)]
    case e <> +srest +b <> +brest:
      Bool.or(cb_match_shift(cb_es, e <> srest, b <> brest), b) <> cb_dp_row(cb_es, srest, brest)
    case _ _:
      Nil{}

def cb_dp(cbs: List<&2, ContractBatch>, +es: List<&2, SelectedEntry>) -> List<&2, Bool>:
  match cbs:
    case Nil{}:
      cb_dp_base(es)
    case cb <> rest:
      cb_dp_row(batch_to_entries(cb), es, cb_dp(rest, es))

def contract_batches_whole(cbs: List<&2, ContractBatch>, es: List<&2, SelectedEntry>) -> Bool:
  bool_list_head(cb_dp(cbs, es))

def verifier_within_budgets(+u: Usage, +b: Budgets) -> Bool:
  Bool.and(usage_within_wire(u, b),
    Bool.and(usage_within_proto(u, b),
      Bool.and(usage_within_plasma(u, b),
        Bool.and(usage_within_contract_cnt(u, b),
          usage_within_account_cnt(u, b)))))

def entries_kind_fields_valid(xs: List<&2, SelectedEntry>) -> Bool:
  match xs:
    case Nil{}:
      True{}
    case SEntry{KindContract{}, _, _, _, _, _, pl} <> rest:
      Bool.and(Nat.is_eq(pl, 0n), entries_kind_fields_valid(rest))
    case SEntry{KindUser{}, _, _, bid, _, _, _} <> rest:
      Bool.and(Nat.is_eq(bid, 0n), entries_kind_fields_valid(rest))

def verify_selected_momentum(+entries: List<&2, SelectedEntry>, base_u: Usage, b: Budgets) -> Bool:
  Bool.and(contracts_precede_users(entries),
    Bool.and(verifier_within_budgets(usage_add(base_u, entries_usage(entries)), b),
      entries_kind_fields_valid(entries)))

def descs_wire(ds: List<&2, DescSpec>) -> Nat:
  match ds:
    case Nil{}:
      0n
    case DSpec{_, _, w, _} <> rest:
      Nat.add(w, descs_wire(rest))

def descs_proto(ds: List<&2, DescSpec>) -> Nat:
  match ds:
    case Nil{}:
      0n
    case DSpec{_, _, _, p} <> rest:
      Nat.add(p, descs_proto(rest))

def batch_work_usage(cb: ContractBatch) -> Usage:
  match cb:
    case CBatch{_, _, _, pw, pp, +ds, _}:
      +cnt = Nat.add(List.length(&2, DescSpec, ds), 1n)
      Use{Nat.add(descs_wire(ds), pw), Nat.add(descs_proto(ds), pp), 0n, cnt, cnt}

def entries_wire(xs: List<&2, SelectedEntry>) -> Nat:
  match xs:
    case Nil{}:
      0n
    case SEntry{_, _, _, _, w, _, _} <> rest:
      Nat.add(w, entries_wire(rest))

def entries_proto(xs: List<&2, SelectedEntry>) -> Nat:
  match xs:
    case Nil{}:
      0n
    case SEntry{_, _, _, _, _, p, _} <> rest:
      Nat.add(p, entries_proto(rest))

def entries_user_plasma(xs: List<&2, SelectedEntry>) -> Nat:
  match xs:
    case Nil{}:
      0n
    case SEntry{KindContract{}, _, _, _, _, _, _} <> rest:
      entries_user_plasma(rest)
    case SEntry{KindUser{}, _, _, _, _, _, pl} <> rest:
      Nat.add(pl, entries_user_plasma(rest))

def momentum_work_from_entries(base_u: Usage, +entries: List<&2, SelectedEntry>) -> Usage:
  match base_u:
    case Use{bw, bp, bpl, bcb, bab}:
      +c_es = take_contract_prefix(entries)
      +u_es = drop_contract_prefix(entries)
      Use{
        Nat.add(bw, Nat.add(entries_wire(c_es), entries_wire(u_es))),
        Nat.add(bp, Nat.add(entries_proto(c_es), entries_proto(u_es))),
        Nat.add(bpl, entries_user_plasma(u_es)),
        Nat.add(bcb, List.length(&2, SelectedEntry, c_es)),
        Nat.add(bab, Nat.add(List.length(&2, SelectedEntry, c_es), List.length(&2, SelectedEntry, u_es)))}
