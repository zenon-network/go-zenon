import Base
import ./model.bend as M

# Concrete witnesses for all 10 witnessed mutants of Phase 7 (`selector_rpc`).
# Evaluates to True{} on the clean model and flips to False{} on every mutant.

# 1. selector-users-before-contracts
def w_01() -> Bool:
  b = {M.Budg{40n, 40n, 20n, 5n, 6n} : M.Budgets}
  cb = {M.CBatch{1n, 10n, 1n, 5n, 5n, Nil{}, True{}} : M.ContractBatch}
  u = {M.UCand{20n, 1n, 10n, 5n, 4n, 4n, 4n, True{}} : M.UserCand}
  r = M.select_momentum([cb], [u], M.zero_usage(), b)
  M.contracts_precede_users(M.sel_entries(r))

# 2. selector-splits-contract-batch
def w_02() -> Bool:
  b = {M.Budg{10n, 10n, 10n, 5n, 5n} : M.Budgets}
  cb = {M.CBatch{1n, 10n, 1n, 5n, 5n, [M.DSpec{11n, 1n, 10n, 10n}], True{}} : M.ContractBatch}
  r = M.apply_one_contract_batch(cb, M.zero_usage(), b, Nil{})
  Nat.is_eq(List.length(&2, M.SelectedEntry, M.sel_entries(r)), 0n)

# 3. selector-forgets-skipped-address
def w_03() -> Bool:
  b = {M.Budg{40n, 40n, 20n, 5n, 6n} : M.Budgets}
  u1 = {M.UCand{20n, 1n, 10n, 5n, 4n, 4n, 4n, False{}} : M.UserCand}
  u2 = {M.UCand{20n, 2n, 10n, 9n, 4n, 4n, 4n, True{}} : M.UserCand}
  r = M.select_users([u1, u2], M.zero_usage(), b, Nil{})
  Bool.not(M.entries_has_addr(M.sel_entries(r), 20n))

# 4. selector-ignores-wire-budget
def w_04() -> Bool:
  +b = {M.Budg{10n, 100n, 100n, 5n, 5n} : M.Budgets}
  u = {M.UCand{20n, 1n, 10n, 5n, 50n, 4n, 4n, True{}} : M.UserCand}
  +r = M.select_users([u], M.zero_usage(), b, Nil{})
  Bool.and(M.usage_within_wire(M.sel_usage(r), b), Nat.is_eq(List.length(&2, M.SelectedEntry, M.sel_entries(r)), 0n))

# 5. selector-ignores-plasma-budget
def w_05() -> Bool:
  +b = {M.Budg{100n, 100n, 10n, 5n, 5n} : M.Budgets}
  u = {M.UCand{20n, 1n, 10n, 5n, 4n, 4n, 50n, True{}} : M.UserCand}
  +r = M.select_users([u], M.zero_usage(), b, Nil{})
  Bool.and(M.usage_within_plasma(M.sel_usage(r), b), Nat.is_eq(List.length(&2, M.SelectedEntry, M.sel_entries(r)), 0n))

# 6. selector-tiebreak-uses-smaller-hash
def w_06() -> Bool:
  +c_lo = {M.UCand{1n, 1n, 5n, 3n, 1n, 1n, 1n, True{}} : M.UserCand}
  +c_hi = {M.UCand{2n, 1n, 5n, 7n, 1n, 1n, 1n, True{}} : M.UserCand}
  Bool.and(M.selector_higher_priority(c_hi, c_lo), M.pool_higher_priority(c_lo, c_hi))

# 7. rpc-batch-cap-skips-tail-truncation
def w_07() -> Bool:
  +r = M.rpc_pack_batch([10n, 12n, 2n], 15n)
  Bool.and(M.batch_is_ok_then_32003_tail(r), Nat.is_eq(M.batch_ok_bytes(r), 10n))

# 8. rpc-batch-count-allows-over-cap
def w_08() -> Bool:
  Bool.and(M.rpc_status_is_ok(M.rpc_batch_count_check(10n, 10n)), Bool.not(M.rpc_status_is_ok(M.rpc_batch_count_check(11n, 10n))))

# 9. rpc-concurrency-gate-allows-257
def w_09() -> Bool:
  Bool.and(M.gate_admitted(M.http_gate_admit(255n, 256n)), Bool.not(M.gate_admitted(M.http_gate_admit(256n, 256n))))

# 10. rpc-ws-sub-ignores-per-conn-cap
def w_10() -> Bool:
  Bool.and(M.ws_sub_ok(M.ws_sub_admit(63n, 63n, 64n, 128n)), Bool.not(M.ws_sub_ok(M.ws_sub_admit(64n, 64n, 64n, 128n))))

# 11. selector-ignores-contract-descendant-work + verifier/work-bound witness
def w_11() -> Bool:
  +b = {M.Budg{20n, 20n, 10n, 3n, 4n} : M.Budgets}
  +bu = {M.Use{2n, 0n, 0n, 0n, 0n} : M.Usage}
  +cb_ok = {M.CBatch{1n, 10n, 1n, 4n, 4n, [M.DSpec{11n, 1n, 5n, 5n}], True{}} : M.ContractBatch}
  +cb_over = {M.CBatch{2n, 12n, 1n, 3n, 3n, [M.DSpec{13n, 1n, 15n, 15n}], True{}} : M.ContractBatch}
  +u1 = {M.UCand{20n, 1n, 10n, 5n, 4n, 4n, 4n, True{}} : M.UserCand}
  +cbs = {[cb_ok, cb_over] : List<&2, M.ContractBatch>}
  +r = M.select_momentum(cbs, [u1], bu, b)
  +es = M.sel_entries(r)
  +want_es = M.entry_append(M.batch_to_entries(cb_ok), [M.uc_to_entry(u1)])
  Bool.and(
    M.entries_eq(es, want_es),
    Bool.and(
      M.verify_selected_momentum(es, bu, b),
      Bool.and(
        M.contract_batches_whole(cbs, M.take_contract_prefix(es)),
        Bool.and(
          M.usage_eq(M.sel_usage(r), M.momentum_work_from_entries(bu, es)),
          M.usage_eq(M.batch_usage(cb_over), M.batch_work_usage(cb_over))))))

def main() -> Bool:
  Bool.and(w_01(),
  Bool.and(w_02(),
  Bool.and(w_03(),
  Bool.and(w_04(),
  Bool.and(w_05(),
  Bool.and(w_06(),
  Bool.and(w_07(),
  Bool.and(w_08(),
  Bool.and(w_09(),
  Bool.and(w_10(),
           w_11()))))))))))
