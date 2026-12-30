import Base
import ../common/arith.bend as Arith
import ./model.bend as M

# Phase 1 Formal Laws (14 non-vacuous universal laws matching spec/09 §3.2).
# Every claim here is open and must be constructively proven in PROOF.bend
# (zero @unsafe, zero ?TODO, passing both --check-only and Lean 4.34.0 --verdict).

# Law 1: FlatOverlay refines a pure reference KV map across arbitrary Put/Delete
# sequences (covering Put/Get same & other key, Delete hiding base/hot, Put after
# Delete), and deleting a nonexistent key preserves base and rolled-back base.
law overlay_refines_reference_map:
  for +base: List<&2, M.KVEntry>
  for +hot: List<&2, M.KVEntry>
  for +ops: List<&2, M.OvOp>
  for +k: Nat
  for +other: Nat
  {M.overlay_get(M.apply_overlay_ops(ops, M.empty_overlay(base, hot)), k) ==
   M.ref_get(M.apply_ref_ops(ops, M.ref_init(base, hot)), k) : Maybe<&2, Nat>}
  & ({M.store_get(base, k) == None{} : Maybe<&2, Nat>} ->
     {M.store_get(M.apply_patch([M.PDel{k}], base), k) == None{} : Maybe<&2, Nat>}
     & {M.store_get(M.apply_patch(M.compute_rollback([M.PDel{k}], base), M.apply_patch([M.PDel{k}], base)), k) == None{} : Maybe<&2, Nat>})
  & ({Nat.is_eq(k, other) == False{} : Bool} ->
     {M.store_get(M.apply_patch([M.PDel{k}], base), other) == M.store_get(base, other) : Maybe<&2, Nat>})

# Law 2: Arbitrary FlatOverlay transaction sequences (Put, Delete, Save, Reset,
# Done — flat, nested, or unmatched Reset/Done) exactly match a snapshot-stack
# reference model on every key, and an unmatched Reset (empty checkpoint stack)
# leaves the entire Overlay state (including pre-Save staged entries) unchanged.
law overlay_transactions_exact:
  for +base: List<&2, M.KVEntry>
  for +hot: List<&2, M.KVEntry>
  for +txs: List<&2, M.TxOp>
  for +k: Nat
  for +st: M.Overlay
  {M.overlay_get(M.overlay_tx_run(txs, M.empty_overlay(base, hot)), k) ==
   M.ref_tx_get(M.ref_tx_run(txs, M.ref_tx_init(base, hot)), k) : Maybe<&2, Nat>}
  & ({M.ov_checkpoints(st) == Nil{} : List<&2, Nat>} ->
     {M.overlay_reset(st) == st : M.Overlay})

# Law 3: FlatOverlay.Changes() is strictly sorted ascending, exactly matches the
# last staged operation (Put or Delete tombstone) for every key, is order-independent
# for distinct keys, and deduplicates overwrites (count == 1, last write wins).
law changes_canonical_sorted_dedup:
  for +st: M.Overlay
  for +base: List<&2, M.KVEntry>
  for +hot: List<&2, M.KVEntry>
  for +k: Nat
  for +k1: Nat
  for +v1: Nat
  for +k2: Nat
  for +v2: Nat
  {M.patch_is_strictly_sorted(M.overlay_changes(st)) == True{} : Bool}
  & {M.patch_lookup(M.overlay_changes(st), k) == M.ov_val_to_patch_lookup(M.ov_lookup(M.ov_entries(st), k)) : M.PatchLookup}
  & ({Nat.is_eq(k1, k2) == False{} : Bool} ->
     {M.overlay_changes(M.overlay_put(M.overlay_put(M.empty_overlay(base, hot), k1, v1), k2, v2)) ==
      M.overlay_changes(M.overlay_put(M.overlay_put(M.empty_overlay(base, hot), k2, v2), k1, v1)) : List<&2, M.PatchEntry>})
  & {M.patch_count_key(M.overlay_changes(M.overlay_put(M.overlay_put(st, k1, v1), k1, v2)), k1) == 1n : Nat}
  & {M.patch_lookup(M.overlay_changes(M.overlay_put(M.overlay_put(st, k1, v1), k1, v2)), k1) == M.FoundPut{v2} : M.PatchLookup}

# Law 4: AccountBlock ChangesHash excludes the account's own SetFrontier keys and keeps all others.
law changes_excludes_own_set_frontier:
  for +st: M.Overlay
  for +k: Nat
  ({M.is_own_set_frontier(k) == True{} : Bool} ->
   {M.patch_has_key(M.account_block_changes(st), k) == False{} : Bool})
  & ({M.is_own_set_frontier(k) == False{} : Bool} ->
     {M.patch_lookup(M.account_block_changes(st), k) == M.patch_lookup(M.overlay_changes(st), k) : M.PatchLookup})

# Law 5: Momentum ChangesHash excludes own SetFrontier keys while preserving confirmed accounts' SetFrontier keys.
law momentum_changes_includes_account_set_frontier:
  for +st: M.Overlay
  for +k: Nat
  ({M.is_own_set_frontier(k) == True{} : Bool} ->
   {M.patch_has_key(M.momentum_changes(st), k) == False{} : Bool})
  & ({M.is_acct_set_frontier(k) == True{} : Bool} ->
     {M.patch_lookup(M.momentum_changes(st), k) == M.patch_lookup(M.overlay_changes(st), k) : M.PatchLookup})

# Law 6: RollbackPatch is an exact left inverse of Apply for every base state and canonical patch.
law rollback_patch_left_inverse:
  for +base: List<&2, M.KVEntry>
  for +p: List<&2, M.PatchEntry>
  for +k: Nat
  for hs: {M.patch_is_strictly_sorted(p) == True{} : Bool}
  {M.store_get(M.apply_patch(M.compute_rollback(p, base), M.apply_patch(p, base)), k) ==
   M.store_get(base, k) : Maybe<&2, Nat>}

# Law 7: Native physical Delete([0x55]||k) is observationally identical to legacy empty-value tombstones.
law native_delete_matches_empty_tombstone:
  for +base: List<&2, M.KVEntry>
  for +p: List<&2, M.PatchEntry>
  for +k: Nat
  {M.store_get(M.apply_patch(p, base), k) ==
   M.legacy_get(M.apply_patch_legacy(p, M.to_legacy(base)), k) : Maybe<&2, Nat>}

# Law 8: Multi-height Pop(N) after Add(N) restores the exact ancestor height
# and frontier state, and cleans both forward [0x66] and rollback [0x77] patch
# entries at every popped height (height < hp <= height + N, including 1 + height).
law pop_n_restores_ancestor_and_cleans_patches:
  for +vs: M.VersionedStore
  for +ps: List<&2, List<&2, M.PatchEntry>>
  for +k: Nat
  for +hp: Nat
  for hs: {M.all_patches_sorted(ps) == True{} : Bool}
  for hfin: {Nat.is_le(M.vs_finalized(vs), M.vs_height(vs)) == True{} : Bool}
  {M.vs_height(M.vs_pop_n(List.length(&2, List<&2, M.PatchEntry>, ps), M.vs_add_many(ps, vs))) ==
   M.vs_height(vs) : Nat}
  & {M.vs_frontier_get(M.vs_pop_n(List.length(&2, List<&2, M.PatchEntry>, ps), M.vs_add_many(ps, vs)), k) ==
     M.vs_frontier_get(vs, k) : Maybe<&2, Nat>}
  & ({Nat.is_lt(M.vs_height(vs), hp) == True{} : Bool} ->
     {Nat.is_le(hp, Nat.add(M.vs_height(vs), List.length(&2, List<&2, M.PatchEntry>, ps))) == True{} : Bool} ->
     {M.vs_has_patch_at(M.vs_pop_n(List.length(&2, List<&2, M.PatchEntry>, ps), M.vs_add_many(ps, vs)), hp) == False{} : Bool})

# Law 9: HotStateCache stays strictly coherent with Frontier across both Add and Pop (no stale values).
law hot_cache_coherent_after_add_and_pop:
  for +vs: M.VersionedStore
  for +p: List<&2, M.PatchEntry>
  for +k: Nat
  for hcoh: {M.vs_hot(vs) == M.vs_frontier(vs) : List<&2, M.KVEntry>}
  for hs: {M.patch_is_strictly_sorted(p) == True{} : Bool}
  for hfin: {Nat.is_le(M.vs_finalized(vs), M.vs_height(vs)) == True{} : Bool}
  {M.vs_hot_get(M.vs_add(vs, p), k) == M.vs_frontier_get(M.vs_add(vs, p), k) : Maybe<&2, Nat>}
  & {M.vs_hot_get(M.vs_pop(M.vs_add(vs, p)), k) == M.vs_frontier_get(M.vs_pop(M.vs_add(vs, p)), k) : Maybe<&2, Nat>}
  & {M.vs_hot_get(M.vs_pop(M.vs_add(vs, p)), k) == M.vs_frontier_get(vs, k) : Maybe<&2, Nat>}

# Law 10: FinalityWatermark forbids Pop at or below finalizedHeight and never exceeds the height:
# Pop and SetFinalizedHeight both preserve finalized <= height, and SetFinalizedHeight(n) is
# monotonic, advancing to exactly n iff finalized < n <= height and otherwise leaving the
# store unchanged (a stale advance above a rolled-back height is ignored, LUP-210 #83).
law finality_watermark_forbids_deep_pop:
  for +vs: M.VersionedStore
  for +new_fin: Nat
  ({Nat.is_le(M.vs_height(vs), M.vs_finalized(vs)) == True{} : Bool} ->
   {M.vs_pop(vs) == vs : M.VersionedStore})
  & ({Nat.is_le(M.vs_finalized(vs), M.vs_height(vs)) == True{} : Bool} ->
     {Nat.is_le(M.vs_finalized(M.vs_pop(vs)), M.vs_height(M.vs_pop(vs))) == True{} : Bool})
  & ({Nat.is_le(M.vs_finalized(vs), M.vs_height(vs)) == True{} : Bool} ->
     {Nat.is_le(M.vs_finalized(M.vs_set_finalized(vs, new_fin)),
                M.vs_height(M.vs_set_finalized(vs, new_fin))) == True{} : Bool})
  & {Nat.is_le(M.vs_finalized(vs), M.vs_finalized(M.vs_set_finalized(vs, new_fin))) == True{} : Bool}
  & ({Bool.and(Nat.is_lt(M.vs_finalized(vs), new_fin), Nat.is_le(new_fin, M.vs_height(vs))) == True{} : Bool} ->
     {M.vs_finalized(M.vs_set_finalized(vs, new_fin)) == new_fin : Nat})
  & ({Bool.and(Nat.is_lt(M.vs_finalized(vs), new_fin), Nat.is_le(new_fin, M.vs_height(vs))) == False{} : Bool} ->
     {M.vs_set_finalized(vs, new_fin) == vs : M.VersionedStore})

# Law 11: ChainCache findValue never returns an entry with height > target and finds exact Put at height h.
law cache_find_value_at_height_exact:
  for +c: List<&2, M.CacheEntry>
  for +a: Nat
  for +h: Nat
  for +v: Nat
  for +target: Nat
  {M.cf_height_le(M.cache_find_found(c, a, target), target) == True{} : Bool}
  & ({M.cache_sorted(c) == True{} : Bool} ->
     {M.cache_find_value(M.cache_put(c, a, h, v), a, h) == Some{M.CVal{v}} : Maybe<&2, M.CacheVal>})

# Law 12: ChainCache Delete writes an explicit zero-marker shadowing older heights while preserving history < h2.
law cache_delete_writes_zero_marker_not_tombstone:
  for +c: List<&2, M.CacheEntry>
  for +a: Nat
  for +h1: Nat
  for +v1: Nat
  for +h2: Nat
  for hs: {M.cache_sorted(c) == True{} : Bool}
  for hlt: {Nat.is_lt(h1, h2) == True{} : Bool}
  {M.cache_has_entry(M.cache_delete(M.cache_put(c, a, h1, v1), a, h2), a, h2) == True{} : Bool}
  & {M.cache_find_value(M.cache_delete(M.cache_put(c, a, h1, v1), a, h2), a, h2) == Some{M.CZero{}} : Maybe<&2, M.CacheVal>}
  & {M.cache_find_value(M.cache_delete(M.cache_put(c, a, h1, v1), a, h2), a, h1) == Some{M.CVal{v1}} : Maybe<&2, M.CacheVal>}

# Law 13: pruneAccountCache(a1, ack) preserves the <= ack baseline so all queries
# for a1 at target >= ack are identical, and never alters any query (at any height)
# for any other beneficiary a2 != a1.
law cache_prune_preserves_queries:
  for +c: List<&2, M.CacheEntry>
  for +a1: Nat
  for +a2: Nat
  for +ack: Nat
  for +target: Nat
  ({Nat.is_le(ack, target) == True{} : Bool} ->
   {M.cache_find_value(M.cache_prune(c, a1, ack), a1, target) ==
    M.cache_find_value(c, a1, target) : Maybe<&2, M.CacheVal>})
  & ({Nat.is_eq(a1, a2) == False{} : Bool} ->
     {M.cache_find_value(M.cache_prune(c, a1, ack), a2, target) ==
      M.cache_find_value(c, a2, target) : Maybe<&2, M.CacheVal>})

# Law 14: Coalesced BatchCommitter matches sequential VersionedStore.Add identically.
law coalesced_commit_equals_sequential_add:
  for +vs: M.VersionedStore
  for +ps: List<&2, List<&2, M.PatchEntry>>
  {M.vs_batch_add(ps, vs) == M.vs_add_many(ps, vs) : M.VersionedStore}
