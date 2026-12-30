import Base
import ../common/arith.bend as Arith
import ./model.bend as M

# Concrete witness checks for all 15 Phase 3 Elections/Index mutants in
# test/bend/elections_index/.
# Every witness evaluates to True{} on the unmutated model and flips to False{}
# when its corresponding mutant is applied to model.bend.

def pd_list_eq(a: List<&2, M.PillarDeleg>, b: List<&2, M.PillarDeleg>) -> Bool:
  match a b:
    case Nil{} Nil{}:
      True{}
    case x <> xs y <> ys:
      Bool.and(M.pd_eq(x, y), pd_list_eq(xs, ys))
    case _ _:
      False{}

def maybe_ms_is_height_ts(mm: Maybe<&2, M.MomStamp>, h: Nat, ts: Nat) -> Bool:
  match mm:
    case None{}:
      False{}
    case Some{M.MStamp{mh, mts, _, _}}:
      Bool.and(Nat.is_eq(mh, h), Nat.is_eq(mts, ts))

def maybe_ms_is_none(mm: Maybe<&2, M.MomStamp>) -> Bool:
  match mm:
    case None{}:
      True{}
    case Some{_}:
      False{}

# 1. index-forgets-old-pillar-on-redelegate
def w_01_index_forgets_old_pillar_on_redelegate() -> Bool:
  ops = {[
    M.OpRegister{1n, 15n},
    M.OpRegister{2n, 15n},
    M.OpCreditZnn{10n, 50n},
    M.OpDelegate{10n, 1n},
    M.OpDelegate{10n, 2n}
  ] : List<&2, M.ChainOp>}
  +s = M.run_ops(ops, M.empty_sys())
  Bool.and(
    Nat.is_eq(M.idx_get_weight(M.sys_idx(s), 1n), 0n),
    Nat.is_eq(M.idx_get_weight(M.sys_idx(s), 2n), 50n))

# 2. index-keeps-revoked-pillar-weight
def w_02_index_keeps_revoked_pillar_weight() -> Bool:
  ops = {[
    M.OpRegister{1n, 15n},
    M.OpCreditZnn{10n, 40n},
    M.OpDelegate{10n, 1n},
    M.OpRevoke{1n}
  ] : List<&2, M.ChainOp>}
  +s = M.run_ops(ops, M.empty_sys())
  Nat.is_eq(M.idx_get_weight(M.sys_idx(s), 1n), 0n)

# 3. index-misses-receiver-znn-credit
def w_03_index_misses_receiver_znn_credit() -> Bool:
  ops = {[
    M.OpRegister{1n, 15n},
    M.OpRegister{2n, 15n},
    M.OpCreditZnn{10n, 60n},
    M.OpCreditZnn{11n, 20n},
    M.OpDelegate{10n, 1n},
    M.OpDelegate{11n, 2n},
    M.OpTransferZnn{10n, 11n, 25n}
  ] : List<&2, M.ChainOp>}
  +s = M.run_ops(ops, M.empty_sys())
  Bool.and(
    Nat.is_eq(M.idx_get_weight(M.sys_idx(s), 1n), 35n),
    Nat.is_eq(M.idx_get_weight(M.sys_idx(s), 2n), 45n))

# 4. index-drifts-on-rollback
def w_04_index_drifts_on_rollback() -> Bool:
  ops = {[
    M.OpRegister{1n, 15n},
    M.OpCreditZnn{10n, 50n},
    M.OpDelegate{10n, 1n},
    M.OpCommit{},
    M.OpCreditZnn{10n, 30n},
    M.OpRollback{}
  ] : List<&2, M.ChainOp>}
  +s = M.run_ops(ops, M.empty_sys())
  Bool.and(
    Nat.is_eq(M.idx_get_weight(M.sys_idx(s), 1n), 50n),
    Nat.is_eq(M.full_scan_weight(M.sys_cs(s), 1n), 50n))

# 5. momentum-before-time-allows-equal
def w_05_momentum_before_time_allows_equal() -> Bool:
  +ms = {[M.MStamp{1n, 10n, 101n, 0n}, M.MStamp{2n, 20n, 102n, 101n}] : List<&2, M.MomStamp>}
  Bool.and(
    maybe_ms_is_height_ts(M.get_momentum_before_time(ms, 20n), 1n, 10n),
    maybe_ms_is_none(M.get_momentum_before_time(ms, 10n)))

# 6. tick-1-uses-tick-formula
def w_06_tick_1_uses_tick_formula() -> Bool:
  Nat.is_eq(M.gen_proof_time(100n, 30n, 1n), 101n)

# 7. unselected-top15-dropped-from-groupB
def w_07_unselected_top15_dropped_from_groupB() -> Bool:
  gb0 = {[M.PD{3n, 20n}] : List<&2, M.PillarDeleg>}
  unsel = {[M.PD{1n, 90n}] : List<&2, M.PillarDeleg>}
  Nat.is_eq(List.length(&2, M.PillarDeleg, M.select_build_groupB(gb0, unsel)), 2n)

# 8. groupB-resorted-after-append
def w_08_groupB_resorted_after_append() -> Bool:
  gb0 = {[M.PD{3n, 20n}] : List<&2, M.PillarDeleg>}
  unsel = {[M.PD{1n, 90n}] : List<&2, M.PillarDeleg>}
  pd_list_eq(M.select_build_groupB(gb0, unsel), [M.PD{3n, 20n}, M.PD{1n, 90n}])

# 9. compound-caches-unfinished-epoch
def w_09_compound_caches_unfinished_epoch() -> Bool:
  cache1 = M.maybe_cache_point(50n, 60n, Nil{}, 1n, M.Pt{10n, 20n, 5n, 3n, 100n, 1n})
  Bool.and(
    Bool.not(M.should_cache_point(50n, 60n)),
    Nat.is_eq(List.length(&2, M.PointCacheEntry, cache1), 0n))

# 10. compound-divides-by-288-when-partial
def w_10_compound_divides_by_288_when_partial() -> Bool:
  Nat.is_eq(M.compound_avg_weight(60n, 2n, 288n), 30n)

# 11. reorg-keeps-stale-period-point
def w_11_reorg_keeps_stale_period_point() -> Bool:
  db_pt = {M.Pt{10n, 99n, 3n, 3n, 50n, 1n} : M.Point}
  fresh_pt = {M.Pt{10n, 77n, 3n, 3n, 80n, 1n} : M.Point}
  Bool.and(
    Bool.not(M.db_point_valid(True{}, 99n, 77n)),
    Nat.is_eq(M.pt_end(M.resolve_cached_point(True{}, db_pt, 77n, fresh_pt)), 77n))

# 12. sort-pd-tiebreak-descending-name
def w_12_sort_pd_tiebreak_descending_name() -> Bool:
  Bool.and(
    M.pd_before(M.PD{1n, 50n}, M.PD{2n, 50n}),
    Bool.not(M.pd_before(M.PD{2n, 50n}, M.PD{1n, 50n})))

# 13. pillar-own-stake-counted-without-delegation
def w_13_pillar_own_stake_counted_without_delegation() -> Bool:
  s = M.apply_op(M.OpRegister{1n, 150n}, M.empty_sys())
  Nat.is_eq(M.idx_get_weight(M.sys_idx(s), 1n), 0n)

# 14. finality-watermark-ignored
def w_14_finality_watermark_ignored() -> Bool:
  Bool.and(
    Nat.is_eq(M.effective_max_reorg(30n, 100n, 90n), 10n),
    Bool.and(
      Nat.is_eq(M.effective_max_reorg(30n, 100n, 100n), 0n),
      Nat.is_eq(M.effective_max_reorg(2n, 50n, 45n), 2n)))

# 15. off-grid-timestamp-accepted
def w_15_off_grid_timestamp_accepted() -> Bool:
  +prods = {[1n, 2n, 3n] : List<&2, Nat>}
  Bool.and(
    M.verify_slot_timestamp(10n, 10n, 3n, prods, 20n, 2n),
    Bool.not(M.verify_slot_timestamp(10n, 10n, 3n, prods, 23n, 2n)))

def main() -> Bool:
  Bool.and(w_01_index_forgets_old_pillar_on_redelegate(),
  Bool.and(w_02_index_keeps_revoked_pillar_weight(),
  Bool.and(w_03_index_misses_receiver_znn_credit(),
  Bool.and(w_04_index_drifts_on_rollback(),
  Bool.and(w_05_momentum_before_time_allows_equal(),
  Bool.and(w_06_tick_1_uses_tick_formula(),
  Bool.and(w_07_unselected_top15_dropped_from_groupB(),
  Bool.and(w_08_groupB_resorted_after_append(),
  Bool.and(w_09_compound_caches_unfinished_epoch(),
  Bool.and(w_10_compound_divides_by_288_when_partial(),
  Bool.and(w_11_reorg_keeps_stale_period_point(),
  Bool.and(w_12_sort_pd_tiebreak_descending_name(),
  Bool.and(w_13_pillar_own_stake_counted_without_delegation(),
  Bool.and(w_14_finality_watermark_ignored(),
           w_15_off_grid_timestamp_accepted()))))))))))))))
