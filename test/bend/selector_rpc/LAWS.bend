import Base
import ../common/arith.bend as Arith
import ./model.bend as M

# Phase 7 (`selector_rpc` — spec/09 §3.8, spec/08 §2.3) open universal consensus laws.
# 4 non-vacuous universal `law` theorems proved constructively in PROOF.bend
# (zero @unsafe, zero ?TODO, passing both --check-only and Lean 4.34.0 --verdict).
# Operational RPC admission/rate/batch caps remain in model.bend/trace.bend and are
# tested in Go; consensus-critical ContentSelector invariants live here.

# =============================================================================
# Law 1: Unified ContentSelector Momentum Selection Specification
# =============================================================================
# Captures all 8 ContentSelector consensus guarantees in one comprehensive spec:
#   (1) Phase 1 embedded contract blocks strictly precede Phase 2 user blocks.
#   (2) Embedded `[ContractSend..., ContractReceive]` batches are strictly atomic
#       (0 or full 1+len(descs) entries, uniform batch_id).
#   (3) Skipped/failed addresses preserve per-address height contiguity.
#   (4) Skipping an invalid address never blocks a valid fitting candidate from
#       any other address.
#   (5) All 5 momentum budgets (wire, proto, userPlasma, contractBlocks,
#       accountBlocks) are respected.
#   (6) Accumulated selector usage equals `base_u + entries_usage(selected)`
#       across all 5 resource dimensions.
#   (7) ContentSelector user priority is a strict partial order (irreflexive,
#       asymmetric, transitive).
#   (8) Any valid unskipped user block fitting all 5 budgets is accepted with
#       exact usage delta and unchanged skipped set.
law selector_momentum_spec:
  for +contracts: List<&2, M.ContractBatch>
  for +users: List<&2, M.UserCand>
  for +cb: M.ContractBatch
  for +u1: M.UserCand
  for +u2: M.UserCand
  for +u3: M.UserCand
  for +base_u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  for +target: Nat
  {M.contracts_precede_users(M.sel_entries(M.select_momentum(contracts, users, base_u, b))) == True{} : Bool}
  & {Bool.or(
       Nat.is_eq(List.length(&2, M.SelectedEntry, M.sel_entries(M.apply_one_contract_batch(cb, base_u, b, sk))), 0n),
       Nat.is_eq(
         List.length(&2, M.SelectedEntry, M.sel_entries(M.apply_one_contract_batch(cb, base_u, b, sk))),
         1n+List.length(&2, M.DescSpec, M.cb_descs(cb)))) == True{} : Bool}
  & {M.entries_all_batch_id(M.sel_entries(M.apply_one_contract_batch(cb, base_u, b, sk)), M.cb_id(cb)) == True{} : Bool}
  & ({M.nat_list_mem(sk, target) == True{} : Bool}
     -> {M.entries_has_addr(M.sel_entries(M.select_users(users, base_u, b, sk)), target) == False{} : Bool})
  & ({M.sel_entries(M.apply_one_user(u1, base_u, b, sk)) == Nil{} : List<&2, M.SelectedEntry>}
     -> {M.entries_has_addr(M.sel_entries(M.select_users(u1 <> users, base_u, b, sk)), M.uc_addr(u1)) == False{} : Bool})
  & ({M.uc_valid(u1) == False{} : Bool}
     -> {M.uc_valid(u2) == True{} : Bool}
     -> {Nat.is_eq(M.uc_addr(u1), M.uc_addr(u2)) == False{} : Bool}
     -> {M.nat_list_mem(sk, M.uc_addr(u2)) == False{} : Bool}
     -> {M.usage_fits(M.usage_add(base_u, M.uc_usage(u2)), b) == True{} : Bool}
     -> ({M.entries_has_addr(M.sel_entries(M.select_users([u1, u2], base_u, b, sk)), M.uc_addr(u2)) == True{} : Bool}
         & {M.entries_has_addr(M.sel_entries(M.select_users([u1, u2], base_u, b, sk)), M.uc_addr(u1)) == False{} : Bool}))
  & ({M.usage_within_wire(base_u, b) == True{} : Bool}
     -> {M.usage_within_proto(base_u, b) == True{} : Bool}
     -> {M.usage_within_plasma(base_u, b) == True{} : Bool}
     -> {M.usage_within_contract_cnt(base_u, b) == True{} : Bool}
     -> {M.usage_within_account_cnt(base_u, b) == True{} : Bool}
     -> ({M.usage_within_wire(M.sel_usage(M.select_momentum(contracts, users, base_u, b)), b) == True{} : Bool}
         & {M.usage_within_proto(M.sel_usage(M.select_momentum(contracts, users, base_u, b)), b) == True{} : Bool}
         & {M.usage_within_plasma(M.sel_usage(M.select_momentum(contracts, users, base_u, b)), b) == True{} : Bool}
         & {M.usage_within_contract_cnt(M.sel_usage(M.select_momentum(contracts, users, base_u, b)), b) == True{} : Bool}
         & {M.usage_within_account_cnt(M.sel_usage(M.select_momentum(contracts, users, base_u, b)), b) == True{} : Bool}))
  & {M.sel_usage(M.select_momentum(contracts, users, base_u, b))
     == M.usage_add(base_u, M.entries_usage(M.sel_entries(M.select_momentum(contracts, users, base_u, b)))) : M.Usage}
  & {M.selector_higher_priority(u1, u1) == False{} : Bool}
  & ({M.selector_higher_priority(u1, u2) == True{} : Bool}
     -> {M.selector_higher_priority(u2, u1) == False{} : Bool})
  & ({M.selector_higher_priority(u1, u2) == True{} : Bool}
     -> {M.selector_higher_priority(u2, u3) == True{} : Bool}
     -> {M.selector_higher_priority(u1, u3) == True{} : Bool})
  & ({M.uc_valid(u1) == True{} : Bool}
     -> {M.nat_list_mem(sk, M.uc_addr(u1)) == False{} : Bool}
     -> {M.usage_fits(M.usage_add(base_u, M.uc_usage(u1)), b) == True{} : Bool}
     -> {M.apply_one_user(u1, base_u, b, sk)
         == M.SRes{[M.uc_to_entry(u1)], M.usage_add(base_u, M.uc_usage(u1)), sk} : M.SelectRes})

# =============================================================================
# Law 2: Intentional Protocol Tie-Breaker Polarity (`>` vs `<`)
# =============================================================================
# ContentSelector strictly prefers LARGER hash (`>`), while AccountPool strictly
# prefers SMALLER hash (`<`).
law selector_tiebreak_prefers_larger_hash_vs_pool_smaller_hash:
  for +a1: Nat
  for +h1: Nat
  for +a2: Nat
  for +h2: Nat
  for +price: Nat
  for +hash1: Nat
  for +hash2: Nat
  for +w1: Nat
  for +p1: Nat
  for +pl1: Nat
  for +v1: Bool
  for +w2: Nat
  for +p2: Nat
  for +pl2: Nat
  for +v2: Bool
  for h_lt: {Nat.is_lt(hash1, hash2) == True{} : Bool}
  {M.selector_higher_priority(
     M.UCand{a2, h2, price, hash2, w2, p2, pl2, v2},
     M.UCand{a1, h1, price, hash1, w1, p1, pl1, v1}) == True{} : Bool}
  & {M.selector_higher_priority(
       M.UCand{a1, h1, price, hash1, w1, p1, pl1, v1},
       M.UCand{a2, h2, price, hash2, w2, p2, pl2, v2}) == False{} : Bool}
  & {M.pool_higher_priority(
       M.UCand{a1, h1, price, hash1, w1, p1, pl1, v1},
       M.UCand{a2, h2, price, hash2, w2, p2, pl2, v2}) == True{} : Bool}
  & {M.pool_higher_priority(
       M.UCand{a2, h2, price, hash2, w2, p2, pl2, v2},
       M.UCand{a1, h1, price, hash1, w1, p1, pl1, v1}) == False{} : Bool}

# =============================================================================
# Law 3: Selector-Verifier Alignment (Modeled Bend Verifier)
# =============================================================================
# For every candidate contract batch queue, user candidate queue, base usage
# within all 5 momentum caps, and budget vector `b`, the entries selected by
# `select_momentum` pass the modeled Bend verifier `verify_selected_momentum`
# (phase ordering, independent 5-budget verification, kind-field validity) AND
# every selected contract batch is whole/non-split. (Go-level stateful checks
# outside the selector model, such as stored-frontier predecessor validation in
# `internal/vm/verifier/momentum.go`, are verified in Go verifier tests.)
law selector_output_passes_verifier:
  for +contracts: List<&2, M.ContractBatch>
  for +users: List<&2, M.UserCand>
  for +base_u: M.Usage
  for +b: M.Budgets
  for h_base: {M.verifier_within_budgets(base_u, b) == True{} : Bool}
  {M.verify_selected_momentum(
     M.sel_entries(M.select_momentum(contracts, users, base_u, b)),
     base_u, b) == True{} : Bool}
  & {M.contract_batches_whole(
       contracts,
       M.take_contract_prefix(M.sel_entries(M.select_momentum(contracts, users, base_u, b)))) == True{} : Bool}

# =============================================================================
# Law 4: Descendant-Inclusive Momentum Work Boundedness & Exact Accounting
# =============================================================================
# Total momentum work INCLUDING contract descendants — total wire bytes, total
# proto content bytes (including all `DescSpec` descendants), total user plasma,
# total contract blocks (roots + descendants), and total account blocks — equals
# the exact sum of `base_u` + all selected contract roots + descendants + user
# blocks, and does not exceed any of the five momentum caps `b` (`<=`, equality
# with a cap permitted) whenever `base_u` is already within all five caps.
law momentum_work_bounded:
  for +cb: M.ContractBatch
  for +contracts: List<&2, M.ContractBatch>
  for +users: List<&2, M.UserCand>
  for +base_u: M.Usage
  for +b: M.Budgets
  {M.batch_usage(cb) == M.batch_work_usage(cb) : M.Usage}
  & {M.entries_usage(M.batch_to_entries(cb)) == M.batch_work_usage(cb) : M.Usage}
  & {M.sel_usage(M.select_momentum(contracts, users, base_u, b))
     == M.momentum_work_from_entries(base_u, M.sel_entries(M.select_momentum(contracts, users, base_u, b))) : M.Usage}
  & ({M.verifier_within_budgets(base_u, b) == True{} : Bool}
     -> ({M.usage_within_wire(
            M.momentum_work_from_entries(base_u, M.sel_entries(M.select_momentum(contracts, users, base_u, b))), b) == True{} : Bool}
         & {M.usage_within_proto(
              M.momentum_work_from_entries(base_u, M.sel_entries(M.select_momentum(contracts, users, base_u, b))), b) == True{} : Bool}
         & {M.usage_within_plasma(
              M.momentum_work_from_entries(base_u, M.sel_entries(M.select_momentum(contracts, users, base_u, b))), b) == True{} : Bool}
         & {M.usage_within_contract_cnt(
              M.momentum_work_from_entries(base_u, M.sel_entries(M.select_momentum(contracts, users, base_u, b))), b) == True{} : Bool}
         & {M.usage_within_account_cnt(
              M.momentum_work_from_entries(base_u, M.sel_entries(M.select_momentum(contracts, users, base_u, b))), b) == True{} : Bool}))
