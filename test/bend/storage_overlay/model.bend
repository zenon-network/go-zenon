import Base
import ../common/arith.bend as Arith

# Phase 1 formal model: FlatOverlay (single-pass lookup, append-only undo log,
# Save/Reset/Done checkpoints, canonical sorted deduplicated Patch, SetFrontier
# exclusion boundaries), VersionedStore (native physical Delete vs legacy empty
# tombstone, RollbackPatch left-inverse, Pop patch cleanup, HotStateCache
# coherence, FinalityWatermark, BatchCommitter), and ChainCache (height-indexed
# findValue, zero-marker Delete, pruneAccountCache baseline preservation).
# Zero @unsafe, zero ?TODO, strict left-to-right structural termination.

# =============================================================================
# 1. Core KVStore, Legacy Tombstone Store, and Patch Types
# =============================================================================

type KVEntry is Data:
  KV{key: Nat, val: Nat}

type LegacyEntry is Data:
  LVal{key: Nat, val: Nat}
  LTomb{key: Nat}

type PatchEntry is Data:
  PPut{key: Nat, val: Nat}
  PDel{key: Nat}

type PatchLookup is Data:
  PNone{}
  FoundPut{val: Nat}
  FoundDel{}

def pe_key(e: PatchEntry) -> Nat:
  match e:
    case PPut{k, _}:
      k
    case PDel{k}:
      k

def pick_maybe_nat(hit: Bool, v: Nat, fallback: Maybe<&2, Nat>) -> Maybe<&2, Nat>:
  match hit:
    case True{}:
      Some{v}
    case False{}:
      fallback

def store_get(s: List<&2, KVEntry>, +k: Nat) -> Maybe<&2, Nat>:
  match s:
    case Nil{}:
      None{}
    case KV{ek, ev} <> rest:
      pick_maybe_nat(Nat.is_eq(ek, k), ev, store_get(rest, k))

def store_remove_keep(drop: Bool, e: KVEntry, rest: List<&2, KVEntry>) -> List<&2, KVEntry>:
  match drop:
    case True{}:
      rest
    case False{}:
      e <> rest

def store_remove(s: List<&2, KVEntry>, +k: Nat) -> List<&2, KVEntry>:
  match s:
    case Nil{}:
      Nil{}
    case KV{+ek, ev} <> rest:
      store_remove_keep(Nat.is_eq(ek, k), KV{ek, ev}, store_remove(rest, k))

def store_put(s: List<&2, KVEntry>, +k: Nat, v: Nat) -> List<&2, KVEntry>:
  KV{k, v} <> store_remove(s, k)

def store_delete(s: List<&2, KVEntry>, k: Nat) -> List<&2, KVEntry>:
  store_remove(s, k)

# Legacy empty-value tombstone store (models legacy go-zenon Put([0x55]||k, []))
def pick_tomb_none(hit: Bool, fallback: Maybe<&2, Nat>) -> Maybe<&2, Nat>:
  match hit:
    case True{}:
      None{}
    case False{}:
      fallback

def legacy_get(s: List<&2, LegacyEntry>, +k: Nat) -> Maybe<&2, Nat>:
  match s:
    case Nil{}:
      None{}
    case LVal{ek, ev} <> rest:
      pick_maybe_nat(Nat.is_eq(ek, k), ev, legacy_get(rest, k))
    case LTomb{ek} <> rest:
      pick_tomb_none(Nat.is_eq(ek, k), legacy_get(rest, k))

def legacy_remove_keep(drop: Bool, e: LegacyEntry, rest: List<&2, LegacyEntry>) -> List<&2, LegacyEntry>:
  match drop:
    case True{}:
      rest
    case False{}:
      e <> rest

def legacy_remove(s: List<&2, LegacyEntry>, +k: Nat) -> List<&2, LegacyEntry>:
  match s:
    case Nil{}:
      Nil{}
    case LVal{+ek, ev} <> rest:
      legacy_remove_keep(Nat.is_eq(ek, k), LVal{ek, ev}, legacy_remove(rest, k))
    case LTomb{+ek} <> rest:
      legacy_remove_keep(Nat.is_eq(ek, k), LTomb{ek}, legacy_remove(rest, k))

def legacy_put(s: List<&2, LegacyEntry>, +k: Nat, v: Nat) -> List<&2, LegacyEntry>:
  LVal{k, v} <> legacy_remove(s, k)

def legacy_delete(s: List<&2, LegacyEntry>, +k: Nat) -> List<&2, LegacyEntry>:
  LTomb{k} <> legacy_remove(s, k)

def to_legacy(s: List<&2, KVEntry>) -> List<&2, LegacyEntry>:
  match s:
    case Nil{}:
      Nil{}
    case KV{k, v} <> rest:
      LVal{k, v} <> to_legacy(rest)

# Patch application (native physical Delete vs legacy empty tombstone)
def apply_entry(e: PatchEntry, s: List<&2, KVEntry>) -> List<&2, KVEntry>:
  match e:
    case PPut{k, v}:
      store_put(s, k, v)
    case PDel{k}:
      store_delete(s, k)

def apply_patch(p: List<&2, PatchEntry>, s: List<&2, KVEntry>) -> List<&2, KVEntry>:
  match p:
    case Nil{}:
      s
    case e <> rest:
      apply_patch(rest, apply_entry(e, s))

def apply_entry_legacy(e: PatchEntry, s: List<&2, LegacyEntry>) -> List<&2, LegacyEntry>:
  match e:
    case PPut{k, v}:
      legacy_put(s, k, v)
    case PDel{k}:
      legacy_delete(s, k)

def apply_patch_legacy(p: List<&2, PatchEntry>, s: List<&2, LegacyEntry>) -> List<&2, LegacyEntry>:
  match p:
    case Nil{}:
      s
    case e <> rest:
      apply_patch_legacy(rest, apply_entry_legacy(e, s))

# =============================================================================
# 2. Patch Sorting, Strict Ordering, Deduplication & Inspection
# =============================================================================

def patch_all_gt(p: List<&2, PatchEntry>, +bound: Nat) -> Bool:
  match p:
    case Nil{}:
      True{}
    case e <> rest:
      Bool.and(Nat.is_lt(bound, pe_key(e)), patch_all_gt(rest, bound))

def patch_is_strictly_sorted(p: List<&2, PatchEntry>) -> Bool:
  match p:
    case Nil{}:
      True{}
    case e <> +rest:
      Bool.and(patch_all_gt(rest, pe_key(e)), patch_is_strictly_sorted(rest))

def pe_to_lookup(e: PatchEntry) -> PatchLookup:
  match e:
    case PPut{_, v}:
      FoundPut{v}
    case PDel{_}:
      FoundDel{}

def pick_patch_lookup(hit: Bool, e: PatchEntry, fallback: PatchLookup) -> PatchLookup:
  match hit:
    case True{}:
      pe_to_lookup(e)
    case False{}:
      fallback

def patch_lookup(p: List<&2, PatchEntry>, +k: Nat) -> PatchLookup:
  match p:
    case Nil{}:
      PNone{}
    case +e <> rest:
      pick_patch_lookup(Nat.is_eq(pe_key(e), k), e, patch_lookup(rest, k))

def patch_has_key(p: List<&2, PatchEntry>, +k: Nat) -> Bool:
  match p:
    case Nil{}:
      False{}
    case e <> rest:
      Bool.or(Nat.is_eq(pe_key(e), k), patch_has_key(rest, k))

def patch_count_step(hit: Bool, rest_count: Nat) -> Nat:
  match hit:
    case True{}:
      1n+rest_count
    case False{}:
      rest_count

def patch_count_key(p: List<&2, PatchEntry>, +k: Nat) -> Nat:
  match p:
    case Nil{}:
      0n
    case e <> rest:
      patch_count_step(Nat.is_eq(pe_key(e), k), patch_count_key(rest, k))

def insert_patch_step(
  lt: Bool,
  e: PatchEntry,
  h: PatchEntry,
  t: List<&2, PatchEntry>,
  rec: List<&2, PatchEntry>
) -> List<&2, PatchEntry>:
  match lt:
    case True{}:
      e <> h <> t
    case False{}:
      h <> rec

def insert_patch_entry(ps: List<&2, PatchEntry>, +e: PatchEntry) -> List<&2, PatchEntry>:
  match ps:
    case Nil{}:
      [e]
    case +h <> +t:
      insert_patch_step(Nat.is_lt(pe_key(e), pe_key(h)), e, h, t, insert_patch_entry(t, e))

def sort_patch(ps: List<&2, PatchEntry>) -> List<&2, PatchEntry>:
  match ps:
    case Nil{}:
      Nil{}
    case e <> rest:
      insert_patch_entry(sort_patch(rest), e)

def patch_sort_enabled() -> Bool:
  True{}

def maybe_sort_patch(enabled: Bool, ps: List<&2, PatchEntry>) -> List<&2, PatchEntry>:
  match enabled:
    case True{}:
      sort_patch(ps)
    case False{}:
      ps

def patch_entry_eq(a: PatchEntry, b: PatchEntry) -> Bool:
  match a b:
    case PPut{k1, v1} PPut{k2, v2}:
      Bool.and(Nat.is_eq(k1, k2), Nat.is_eq(v1, v2))
    case PDel{k1} PDel{k2}:
      Nat.is_eq(k1, k2)
    case _ _:
      False{}

def patch_eq(xs: List<&2, PatchEntry>, ys: List<&2, PatchEntry>) -> Bool:
  match xs ys:
    case Nil{} Nil{}:
      True{}
    case a <> at b <> bt:
      Bool.and(patch_entry_eq(a, b), patch_eq(at, bt))
    case _ _:
      False{}

def maybe_nat_eq(a: Maybe<&2, Nat>, b: Maybe<&2, Nat>) -> Bool:
  match a b:
    case None{} None{}:
      True{}
    case Some{x} Some{y}:
      Nat.is_eq(x, y)
    case _ _:
      False{}

# =============================================================================
# 3. FlatOverlay with Append-Only Undo Log, Checkpoints & SetFrontier Filters
# =============================================================================

type OvVal is Data:
  OvPut{val: Nat}
  OvDel{}

type OvEntry is Data:
  OE{key: Nat, val: OvVal}

type UndoEntry is Data:
  Undo{key: Nat, prev: Maybe<&2, OvVal>}

type RewindRes is Data:
  RW{entries: List<&2, OvEntry>, undo: List<&2, UndoEntry>}

type Overlay is Data:
  Ov{
    base: List<&2, KVEntry>,
    hot: List<&2, KVEntry>,
    entries: List<&2, OvEntry>,
    undo: List<&2, UndoEntry>,
    checkpoints: List<&2, Nat>
  }

type OvOp is Data:
  OpPut{key: Nat, val: Nat}
  OpDel{key: Nat}

def rw_entries(r: RewindRes) -> List<&2, OvEntry>:
  match r:
    case RW{es, _}:
      es

def rw_undo(r: RewindRes) -> List<&2, UndoEntry>:
  match r:
    case RW{_, u}:
      u

def ov_entries(st: Overlay) -> List<&2, OvEntry>:
  match st:
    case Ov{_, _, entries, _, _}:
      entries

def ov_checkpoints(st: Overlay) -> List<&2, Nat>:
  match st:
    case Ov{_, _, _, _, cps}:
      cps

def ov_val_to_patch_lookup(mv: Maybe<&2, OvVal>) -> PatchLookup:
  match mv:
    case None{}:
      PNone{}
    case Some{OvPut{v}}:
      FoundPut{v}
    case Some{OvDel{}}:
      FoundDel{}

def empty_overlay(base: List<&2, KVEntry>, hot: List<&2, KVEntry>) -> Overlay:
  Ov{base, hot, Nil{}, Nil{}, Nil{}}

def pick_maybe_ov(hit: Bool, ov: OvVal, fallback: Maybe<&2, OvVal>) -> Maybe<&2, OvVal>:
  match hit:
    case True{}:
      Some{ov}
    case False{}:
      fallback

def ov_lookup(es: List<&2, OvEntry>, +k: Nat) -> Maybe<&2, OvVal>:
  match es:
    case Nil{}:
      None{}
    case OE{ek, ov} <> rest:
      pick_maybe_ov(Nat.is_eq(ek, k), ov, ov_lookup(rest, k))

def ov_remove_keep(drop: Bool, e: OvEntry, rest: List<&2, OvEntry>) -> List<&2, OvEntry>:
  match drop:
    case True{}:
      rest
    case False{}:
      e <> rest

def ov_remove(es: List<&2, OvEntry>, +k: Nat) -> List<&2, OvEntry>:
  match es:
    case Nil{}:
      Nil{}
    case OE{+ek, ov} <> rest:
      ov_remove_keep(Nat.is_eq(ek, k), OE{ek, ov}, ov_remove(rest, k))

def ov_restore(es: List<&2, OvEntry>, +k: Nat, prev: Maybe<&2, OvVal>) -> List<&2, OvEntry>:
  match prev:
    case None{}:
      ov_remove(es, k)
    case Some{ov}:
      OE{k, ov} <> ov_remove(es, k)

def overlay_fallback_hot(mv: Maybe<&2, Nat>, base: List<&2, KVEntry>, k: Nat) -> Maybe<&2, Nat>:
  match mv:
    case Some{v}:
      Some{v}
    case None{}:
      store_get(base, k)

def overlay_fallback_get(hot: List<&2, KVEntry>, base: List<&2, KVEntry>, +k: Nat) -> Maybe<&2, Nat>:
  overlay_fallback_hot(store_get(hot, k), base, k)

def overlay_deleted_result(hot: List<&2, KVEntry>, base: List<&2, KVEntry>, k: Nat) -> Maybe<&2, Nat>:
  None{}

def overlay_get_dispatch(
  mo: Maybe<&2, OvVal>,
  hot: List<&2, KVEntry>,
  base: List<&2, KVEntry>,
  k: Nat
) -> Maybe<&2, Nat>:
  match mo:
    case Some{OvPut{v}}:
      Some{v}
    case Some{OvDel{}}:
      overlay_deleted_result(hot, base, k)
    case None{}:
      overlay_fallback_get(hot, base, k)

def overlay_get(st: Overlay, +k: Nat) -> Maybe<&2, Nat>:
  match st:
    case Ov{base, hot, entries, _, _}:
      overlay_get_dispatch(ov_lookup(entries, k), hot, base, k)

def bump_checkpoint(cps: List<&2, Nat>) -> List<&2, Nat>:
  match cps:
    case Nil{}:
      Nil{}
    case d <> rest:
      (1n+d) <> rest

def overlay_write(st: Overlay, +k: Nat, ov: OvVal) -> Overlay:
  match st:
    case Ov{base, hot, +entries, undo, cps}:
      prev = ov_lookup(entries, k)
      Ov{base, hot, OE{k, ov} <> entries, Undo{k, prev} <> undo, bump_checkpoint(cps)}

def overlay_put(st: Overlay, k: Nat, v: Nat) -> Overlay:
  overlay_write(st, k, OvPut{v})

def overlay_delete(st: Overlay, k: Nat) -> Overlay:
  overlay_write(st, k, OvDel{})

def apply_overlay_op(st: Overlay, op: OvOp) -> Overlay:
  match op:
    case OpPut{k, v}:
      overlay_put(st, k, v)
    case OpDel{k}:
      overlay_delete(st, k)

def apply_overlay_ops(ops: List<&2, OvOp>, st: Overlay) -> Overlay:
  match ops:
    case Nil{}:
      st
    case op <> rest:
      apply_overlay_ops(rest, apply_overlay_op(st, op))

def overlay_save(st: Overlay) -> Overlay:
  match st:
    case Ov{base, hot, entries, undo, cps}:
      Ov{base, hot, entries, undo, 0n <> cps}

def rewind_undo(n: Nat, entries: List<&2, OvEntry>, undo: List<&2, UndoEntry>) -> RewindRes:
  match n undo:
    case 0n u:
      RW{entries, u}
    case 1n+_ Nil{}:
      RW{entries, Nil{}}
    case 1n+np Undo{k, prev} <> urest:
      rewind_undo(np, ov_restore(entries, k, prev), urest)

def overlay_reset_steps(d: Nat, undo: List<&2, UndoEntry>) -> Nat:
  d

def overlay_reset(st: Overlay) -> Overlay:
  match st:
    case Ov{base, hot, entries, undo, Nil{}}:
      Ov{base, hot, entries, undo, Nil{}}
    case Ov{base, hot, entries, +undo, d <> rest}:
      steps = overlay_reset_steps(d, undo)
      +rw = rewind_undo(steps, entries, undo)
      Ov{base, hot, rw_entries(rw), rw_undo(rw), rest}

def merge_cp(d: Nat, rest: List<&2, Nat>) -> List<&2, Nat>:
  match rest:
    case Nil{}:
      Nil{}
    case outer <> tail:
      Nat.add(d, outer) <> tail

def overlay_done_keep() -> Bool:
  True{}

def overlay_done_dispatch(
  keep: Bool,
  base: List<&2, KVEntry>,
  hot: List<&2, KVEntry>,
  entries: List<&2, OvEntry>,
  undo: List<&2, UndoEntry>,
  +d: Nat,
  rest: List<&2, Nat>
) -> Overlay:
  match keep:
    case True{}:
      Ov{base, hot, entries, undo, merge_cp(d, rest)}
    case False{}:
      +rw = rewind_undo(d, entries, undo)
      Ov{base, hot, rw_entries(rw), rw_undo(rw), rest}

def overlay_done(st: Overlay) -> Overlay:
  match st:
    case Ov{base, hot, entries, undo, Nil{}}:
      Ov{base, hot, entries, undo, Nil{}}
    case Ov{base, hot, entries, undo, d <> rest}:
      overlay_done_dispatch(overlay_done_keep(), base, hot, entries, undo, d, rest)

# Converting overlay entries to Patch with deduplication & canonical sorting
def ov_entry_to_patch(e: OvEntry) -> PatchEntry:
  match e:
    case OE{k, OvPut{v}}:
      PPut{k, v}
    case OE{k, OvDel{}}:
      PDel{k}

def ov_entries_raw(es: List<&2, OvEntry>) -> List<&2, PatchEntry>:
  match es:
    case Nil{}:
      Nil{}
    case e <> rest:
      ov_entry_to_patch(e) <> ov_entries_raw(rest)

def nat_mem(xs: List<&2, Nat>, +k: Nat) -> Bool:
  match xs:
    case Nil{}:
      False{}
    case x <> rest:
      Bool.or(Nat.is_eq(x, k), nat_mem(rest, k))

def ov_entries_dedup_step(
  seen_hit: Bool,
  pe: PatchEntry,
  k: Nat,
  seen: List<&2, Nat>,
  cont: List<&2, Nat> -> List<&2, PatchEntry>
) -> List<&2, PatchEntry>:
  match seen_hit:
    case True{}:
      cont(seen)
    case False{}:
      pe <> cont(k <> seen)

def ov_entries_dedup_go(es: List<&2, OvEntry>, +seen: List<&2, Nat>) -> List<&2, PatchEntry>:
  match es:
    case Nil{}:
      Nil{}
    case OE{+k, ov} <> rest:
      ov_entries_dedup_step(
        nat_mem(seen, k),
        ov_entry_to_patch(OE{k, ov}),
        k,
        seen,
        s => ov_entries_dedup_go(rest, s))

def dedup_patch_enabled() -> Bool:
  True{}

def ov_entries_to_patch_dispatch(dedup: Bool, es: List<&2, OvEntry>) -> List<&2, PatchEntry>:
  match dedup:
    case True{}:
      ov_entries_dedup_go(es, Nil{})
    case False{}:
      ov_entries_raw(es)

def overlay_changes(st: Overlay) -> List<&2, PatchEntry>:
  match st:
    case Ov{_, _, entries, _, _}:
      maybe_sort_patch(patch_sort_enabled(), ov_entries_to_patch_dispatch(dedup_patch_enabled(), entries))

# SetFrontier boundary classification (spec/03 §4.1 & spec/09 §3.2):
#   k in {0, 1, 2}       : store's OWN SetFrontier keys ([0x00], [0x01..], [0x02..])
#   k in {3, 4, 5}       : confirmed account's SetFrontier keys ([0x03||addr||0x00..0x02])
#   k >= 6               : regular state keys
def is_own_set_frontier(k: Nat) -> Bool:
  Nat.is_lt(k, 3n)

def is_acct_set_frontier(+k: Nat) -> Bool:
  Bool.and(Nat.is_ge(k, 3n), Nat.is_lt(k, 6n))

def filter_patch_step(keep: Bool, e: PatchEntry, rest: List<&2, PatchEntry>) -> List<&2, PatchEntry>:
  match keep:
    case True{}:
      e <> rest
    case False{}:
      rest

def exclude_own_set_frontier() -> Bool:
  True{}

def keep_acct_set_frontier_in_mom() -> Bool:
  True{}

def filter_own_sf(p: List<&2, PatchEntry>) -> List<&2, PatchEntry>:
  match p:
    case Nil{}:
      Nil{}
    case +e <> rest:
      filter_patch_step(Bool.not(is_own_set_frontier(pe_key(e))), e, filter_own_sf(rest))

def filter_own_and_acct_sf(p: List<&2, PatchEntry>) -> List<&2, PatchEntry>:
  match p:
    case Nil{}:
      Nil{}
    case +e <> rest:
      +k = pe_key(e)
      drop = Bool.or(is_own_set_frontier(k), is_acct_set_frontier(k))
      filter_patch_step(Bool.not(drop), e, filter_own_and_acct_sf(rest))

def account_block_changes_dispatch(excl: Bool, p: List<&2, PatchEntry>) -> List<&2, PatchEntry>:
  match excl:
    case True{}:
      filter_own_sf(p)
    case False{}:
      p

def account_block_changes(st: Overlay) -> List<&2, PatchEntry>:
  account_block_changes_dispatch(exclude_own_set_frontier(), overlay_changes(st))

def momentum_changes_dispatch(keep_acct: Bool, p: List<&2, PatchEntry>) -> List<&2, PatchEntry>:
  match keep_acct:
    case True{}:
      filter_own_sf(p)
    case False{}:
      filter_own_and_acct_sf(p)

def momentum_changes(st: Overlay) -> List<&2, PatchEntry>:
  momentum_changes_dispatch(keep_acct_set_frontier_in_mom(), overlay_changes(st))

# =============================================================================
# 4. VersionedStore: RollbackPatch, Native Delete, Pop, HotStateCache, BatchCommitter
# =============================================================================

def rb_entry_put_existing(k: Nat, prior: Nat, post: Nat) -> PatchEntry:
  PPut{k, prior}

def rb_entry_del_existing(k: Nat, prior: Nat) -> List<&2, PatchEntry>:
  [PPut{k, prior}]

def rb_entry_del_absent(k: Nat) -> List<&2, PatchEntry>:
  Nil{}

def rb_for_put(k: Nat, post: Nat, prev: Maybe<&2, Nat>) -> List<&2, PatchEntry>:
  match prev:
    case Some{prior}:
      [rb_entry_put_existing(k, prior, post)]
    case None{}:
      [PDel{k}]

def rb_for_del(k: Nat, prev: Maybe<&2, Nat>) -> List<&2, PatchEntry>:
  match prev:
    case Some{prior}:
      rb_entry_del_existing(k, prior)
    case None{}:
      rb_entry_del_absent(k)

def rb_for_entry(base: List<&2, KVEntry>, e: PatchEntry) -> List<&2, PatchEntry>:
  match e:
    case PPut{+k, post}:
      rb_for_put(k, post, store_get(base, k))
    case PDel{+k}:
      rb_for_del(k, store_get(base, k))

def compute_rollback(p: List<&2, PatchEntry>, +base: List<&2, KVEntry>) -> List<&2, PatchEntry>:
  match p:
    case Nil{}:
      Nil{}
    case e <> rest:
      List.append(&2, PatchEntry, rb_for_entry(base, e), compute_rollback(rest, base))

type HeightPatch is Data:
  HP{height: Nat, patch: List<&2, PatchEntry>}

def pick_maybe_patch(
  hit: Bool,
  p: List<&2, PatchEntry>,
  fallback: Maybe<&2, List<&2, PatchEntry>>
) -> Maybe<&2, List<&2, PatchEntry>>:
  match hit:
    case True{}:
      Some{p}
    case False{}:
      fallback

def hp_get(hps: List<&2, HeightPatch>, +h: Nat) -> Maybe<&2, List<&2, PatchEntry>>:
  match hps:
    case Nil{}:
      None{}
    case HP{eh, ep} <> rest:
      pick_maybe_patch(Nat.is_eq(eh, h), ep, hp_get(rest, h))

def hp_has(hps: List<&2, HeightPatch>, +h: Nat) -> Bool:
  match hps:
    case Nil{}:
      False{}
    case HP{eh, _} <> rest:
      Bool.or(Nat.is_eq(eh, h), hp_has(rest, h))

def hp_remove_keep(drop: Bool, e: HeightPatch, rest: List<&2, HeightPatch>) -> List<&2, HeightPatch>:
  match drop:
    case True{}:
      rest
    case False{}:
      e <> rest

def hp_remove(hps: List<&2, HeightPatch>, +h: Nat) -> List<&2, HeightPatch>:
  match hps:
    case Nil{}:
      Nil{}
    case HP{+eh, ep} <> rest:
      hp_remove_keep(Nat.is_eq(eh, h), HP{eh, ep}, hp_remove(rest, h))

type VersionedStore is Data:
  VS{
    height: Nat,
    finalized: Nat,
    frontier: List<&2, KVEntry>,
    hot: List<&2, KVEntry>,
    fwd_patches: List<&2, HeightPatch>,
    rb_patches: List<&2, HeightPatch>
  }

def vs_empty() -> VersionedStore:
  VS{0n, 0n, Nil{}, Nil{}, Nil{}, Nil{}}

def vs_height(vs: VersionedStore) -> Nat:
  match vs:
    case VS{h, _, _, _, _, _}:
      h

def vs_finalized(vs: VersionedStore) -> Nat:
  match vs:
    case VS{_, fin, _, _, _, _}:
      fin

def vs_frontier(vs: VersionedStore) -> List<&2, KVEntry>:
  match vs:
    case VS{_, _, fr, _, _, _}:
      fr

def vs_hot(vs: VersionedStore) -> List<&2, KVEntry>:
  match vs:
    case VS{_, _, _, hot, _, _}:
      hot

def vs_rbs(vs: VersionedStore) -> List<&2, HeightPatch>:
  match vs:
    case VS{_, _, _, _, _, rbs}:
      rbs

def vs_frontier_get(vs: VersionedStore, k: Nat) -> Maybe<&2, Nat>:
  match vs:
    case VS{_, _, fr, _, _, _}:
      store_get(fr, k)

def vs_hot_get(vs: VersionedStore, k: Nat) -> Maybe<&2, Nat>:
  match vs:
    case VS{_, _, _, hot, _, _}:
      store_get(hot, k)

def vs_has_patch_at(vs: VersionedStore, +h: Nat) -> Bool:
  match vs:
    case VS{_, _, _, _, fwds, rbs}:
      Bool.or(hp_has(fwds, h), hp_has(rbs, h))

def vs_set_finalized_do(
  advance: Bool,
  h: Nat,
  old_fin: Nat,
  fin: Nat,
  fr: List<&2, KVEntry>,
  hot: List<&2, KVEntry>,
  fwds: List<&2, HeightPatch>,
  rbs: List<&2, HeightPatch>
) -> VersionedStore:
  match advance:
    case True{}:
      VS{h, fin, fr, hot, fwds, rbs}
    case False{}:
      VS{h, old_fin, fr, hot, fwds, rbs}

# SetFinalizedHeight(fin) advances the FinalityWatermark to fin iff
# old_fin < fin <= height (checked under commitMu in Go, LUP-210 #83) and
# otherwise leaves the store unchanged, so finalized <= height always holds.
def vs_set_finalized(vs: VersionedStore, +fin: Nat) -> VersionedStore:
  match vs:
    case VS{+h, +old_fin, fr, hot, fwds, rbs}:
      vs_set_finalized_do(Bool.and(Nat.is_lt(old_fin, fin), Nat.is_le(fin, h)), h, old_fin, fin, fr, hot, fwds, rbs)

def vs_add(vs: VersionedStore, +p: List<&2, PatchEntry>) -> VersionedStore:
  match vs:
    case VS{h, fin, +fr, hot, fwds, rbs}:
      +h1 = {1n+h : Nat}
      rb = compute_rollback(p, fr)
      fr1 = apply_patch(p, fr)
      hot1 = apply_patch(p, hot)
      VS{h1, fin, fr1, hot1, HP{h1, p} <> hp_remove(fwds, h1), HP{h1, rb} <> hp_remove(rbs, h1)}

def pop_clean_patches(hps: List<&2, HeightPatch>, h: Nat) -> List<&2, HeightPatch>:
  hp_remove(hps, h)

def pop_update_hot(rb: List<&2, PatchEntry>, hot: List<&2, KVEntry>) -> List<&2, KVEntry>:
  apply_patch(rb, hot)

def vs_pop_do(
  blocked: Bool,
  +h: Nat,
  fin: Nat,
  fr: List<&2, KVEntry>,
  hot: List<&2, KVEntry>,
  fwds: List<&2, HeightPatch>,
  +rbs: List<&2, HeightPatch>
) -> VersionedStore:
  match blocked h:
    case True{} _:
      VS{h, fin, fr, hot, fwds, rbs}
    case False{} 0n:
      VS{0n, fin, fr, hot, fwds, rbs}
    case False{} 1n+hp:
      +rb = Maybe.default(&2, List<&2, PatchEntry>, hp_get(rbs, 1n+hp), Nil{})
      fr1 = apply_patch(rb, fr)
      hot1 = pop_update_hot(rb, hot)
      fwds1 = pop_clean_patches(fwds, 1n+hp)
      rbs1 = pop_clean_patches(rbs, 1n+hp)
      VS{hp, fin, fr1, hot1, fwds1, rbs1}

def vs_pop(vs: VersionedStore) -> VersionedStore:
  match vs:
    case VS{+h, +fin, fr, hot, fwds, rbs}:
      vs_pop_do(Nat.is_le(h, fin), h, fin, fr, hot, fwds, rbs)

def vs_add_many(ps: List<&2, List<&2, PatchEntry>>, vs: VersionedStore) -> VersionedStore:
  match ps:
    case Nil{}:
      vs
    case p <> rest:
      vs_add_many(rest, vs_add(vs, p))

def vs_pop_n(n: Nat, vs: VersionedStore) -> VersionedStore:
  match n:
    case 0n:
      vs
    case 1n+np:
      vs_pop_n(np, vs_pop(vs))

def all_patches_sorted(ps: List<&2, List<&2, PatchEntry>>) -> Bool:
  match ps:
    case Nil{}:
      True{}
    case p <> rest:
      Bool.and(patch_is_strictly_sorted(p), all_patches_sorted(rest))

# Coalesced BatchCommitter: stages frontier & per-height [0x66]/[0x77] in one pass
type BatchStage is Data:
  BStage{
    height: Nat,
    frontier: List<&2, KVEntry>,
    hot: List<&2, KVEntry>,
    fwd_patches: List<&2, HeightPatch>,
    rb_patches: List<&2, HeightPatch>
  }

def batch_stage_go(ps: List<&2, List<&2, PatchEntry>>, st: BatchStage) -> BatchStage:
  match ps st:
    case Nil{} s:
      s
    case +p <> rest BStage{h, +fr, hot, fwds, rbs}:
      +h1 = {1n+h : Nat}
      rb = compute_rollback(p, fr)
      fr1 = apply_patch(p, fr)
      hot1 = apply_patch(p, hot)
      batch_stage_go(rest, BStage{h1, fr1, hot1, HP{h1, p} <> hp_remove(fwds, h1), HP{h1, rb} <> hp_remove(rbs, h1)})

def batch_stage_finish(fin: Nat, st: BatchStage) -> VersionedStore:
  match st:
    case BStage{h, fr, hot, fwds, rbs}:
      VS{h, fin, fr, hot, fwds, rbs}

def vs_batch_add(ps: List<&2, List<&2, PatchEntry>>, vs: VersionedStore) -> VersionedStore:
  match vs:
    case VS{h, fin, fr, hot, fwds, rbs}:
      batch_stage_finish(fin, batch_stage_go(ps, BStage{h, fr, hot, fwds, rbs}))

# =============================================================================
# 5. ChainCache: Height-Versioned Reads, Zero-Marker Delete & pruneAccountCache
# =============================================================================

type CacheVal is Data:
  CVal{val: Nat}
  CZero{}

type CacheEntry is Data:
  CE{addr: Nat, height: Nat, val: CacheVal}

def cache_val_eq(a: CacheVal, b: CacheVal) -> Bool:
  match a b:
    case CVal{x} CVal{y}:
      Nat.is_eq(x, y)
    case CZero{} CZero{}:
      True{}
    case _ _:
      False{}

def maybe_cache_val_eq(a: Maybe<&2, CacheVal>, b: Maybe<&2, CacheVal>) -> Bool:
  match a b:
    case None{} None{}:
      True{}
    case Some{x} Some{y}:
      cache_val_eq(x, y)
    case _ _:
      False{}

def ce_lt(+a1: Nat, +h1: Nat, +a2: Nat, +h2: Nat) -> Bool:
  Bool.or(Nat.is_lt(a1, a2), Bool.and(Nat.is_eq(a1, a2), Nat.is_lt(h1, h2)))

def cache_all_gt(c: List<&2, CacheEntry>, +a: Nat, +h: Nat) -> Bool:
  match c:
    case Nil{}:
      True{}
    case CE{ea, eh, _} <> rest:
      Bool.and(ce_lt(a, h, ea, eh), cache_all_gt(rest, a, h))

def cache_sorted(c: List<&2, CacheEntry>) -> Bool:
  match c:
    case Nil{}:
      True{}
    case CE{a, h, _} <> +rest:
      Bool.and(cache_all_gt(rest, a, h), cache_sorted(rest))

def cache_upsert_step(
  lt: Bool,
  eq: Bool,
  e_new: CacheEntry,
  e_cur: CacheEntry,
  rest: List<&2, CacheEntry>,
  rec: List<&2, CacheEntry>
) -> List<&2, CacheEntry>:
  match lt eq:
    case True{} _:
      e_new <> e_cur <> rest
    case False{} True{}:
      e_new <> rest
    case False{} False{}:
      e_cur <> rec

def cache_upsert(c: List<&2, CacheEntry>, +a: Nat, +h: Nat, +v: CacheVal) -> List<&2, CacheEntry>:
  match c:
    case Nil{}:
      [CE{a, h, v}]
    case CE{+ea, +eh, ev} <> +rest:
      cache_upsert_step(
        ce_lt(a, h, ea, eh),
        Bool.and(Nat.is_eq(a, ea), Nat.is_eq(h, eh)),
        CE{a, h, v},
        CE{ea, eh, ev},
        rest,
        cache_upsert(rest, a, h, v))

def cache_remove_keep(drop: Bool, e: CacheEntry, rest: List<&2, CacheEntry>) -> List<&2, CacheEntry>:
  match drop:
    case True{}:
      rest
    case False{}:
      e <> rest

def cache_remove_at(c: List<&2, CacheEntry>, +a: Nat, +h: Nat) -> List<&2, CacheEntry>:
  match c:
    case Nil{}:
      Nil{}
    case CE{+ea, +eh, ev} <> rest:
      hit = Bool.and(Nat.is_eq(ea, a), Nat.is_eq(eh, h))
      cache_remove_keep(hit, CE{ea, eh, ev}, cache_remove_at(rest, a, h))

def cache_put(c: List<&2, CacheEntry>, a: Nat, h: Nat, v: Nat) -> List<&2, CacheEntry>:
  cache_upsert(c, a, h, CVal{v})

def cache_delete_writes_zero() -> Bool:
  True{}

def cache_delete_dispatch(writes_zero: Bool, c: List<&2, CacheEntry>, a: Nat, h: Nat) -> List<&2, CacheEntry>:
  match writes_zero:
    case True{}:
      cache_upsert(c, a, h, CZero{})
    case False{}:
      cache_remove_at(c, a, h)

def cache_delete(c: List<&2, CacheEntry>, a: Nat, h: Nat) -> List<&2, CacheEntry>:
  cache_delete_dispatch(cache_delete_writes_zero(), c, a, h)

def cache_has_entry(c: List<&2, CacheEntry>, +a: Nat, +h: Nat) -> Bool:
  match c:
    case Nil{}:
      False{}
    case CE{ea, eh, _} <> rest:
      Bool.or(Bool.and(Nat.is_eq(ea, a), Nat.is_eq(eh, h)), cache_has_entry(rest, a, h))

# Height-indexed lookup: newest entry for addr with height <= target
def cache_height_ok(h: Nat, target: Nat) -> Bool:
  Nat.is_le(h, target)

type CacheFound is Data:
  CF{height: Nat, val: CacheVal}

def cache_find_step(
  take: Bool,
  h: Nat,
  v: CacheVal,
  acc: Maybe<&2, CacheFound>
) -> Maybe<&2, CacheFound>:
  match take:
    case True{}:
      Some{CF{h, v}}
    case False{}:
      acc

def cache_find_acc(
  c: List<&2, CacheEntry>,
  +a: Nat,
  +target: Nat,
  acc: Maybe<&2, CacheFound>
) -> Maybe<&2, CacheFound>:
  match c:
    case Nil{}:
      acc
    case CE{ea, +eh, ev} <> rest:
      take = Bool.and(Nat.is_eq(ea, a), cache_height_ok(eh, target))
      cache_find_acc(rest, a, target, cache_find_step(take, eh, ev, acc))

def cache_find_found(c: List<&2, CacheEntry>, a: Nat, target: Nat) -> Maybe<&2, CacheFound>:
  cache_find_acc(c, a, target, None{})

def cf_val(mf: Maybe<&2, CacheFound>) -> Maybe<&2, CacheVal>:
  match mf:
    case None{}:
      None{}
    case Some{CF{_, v}}:
      Some{v}

def cf_height_le(mf: Maybe<&2, CacheFound>, target: Nat) -> Bool:
  match mf:
    case None{}:
      True{}
    case Some{CF{h, _}}:
      Nat.is_le(h, target)

def cache_find_value(c: List<&2, CacheEntry>, a: Nat, target: Nat) -> Maybe<&2, CacheVal>:
  cf_val(cache_find_found(c, a, target))

# pruneAccountCache(addr, ackHeight): drops entries of addr <= ack EXCEPT newest <= ack
def has_later_le(c: List<&2, CacheEntry>, +a: Nat, +ack: Nat) -> Bool:
  match c:
    case Nil{}:
      False{}
    case CE{ea, eh, _} <> rest:
      Bool.or(Bool.and(Nat.is_eq(ea, a), Nat.is_le(eh, ack)), has_later_le(rest, a, ack))

def prune_should_drop(has_later: Bool) -> Bool:
  has_later

def cache_prune_keep(drop: Bool, e: CacheEntry, rest: List<&2, CacheEntry>) -> List<&2, CacheEntry>:
  match drop:
    case True{}:
      rest
    case False{}:
      e <> rest

def cache_prune(c: List<&2, CacheEntry>, +a: Nat, +ack: Nat) -> List<&2, CacheEntry>:
  match c:
    case Nil{}:
      Nil{}
    case CE{+ea, +eh, ev} <> +rest:
      eligible = Bool.and(Nat.is_eq(ea, a), Nat.is_le(eh, ack))
      drop = Bool.and(eligible, prune_should_drop(has_later_le(rest, a, ack)))
      cache_prune_keep(drop, CE{ea, eh, ev}, cache_prune(rest, a, ack))

# =============================================================================
# 6. End-to-End Phase 1 Concrete Verification Story
# =============================================================================

def story_storage_overlay_pipeline() -> Bool:
  # 1. FlatOverlay: pre-Save write survives Save->Put/Del->Reset, Done keeps writes,
  #    dedup + sort + SetFrontier account vs momentum separation
  +ov0 = empty_overlay([KV{10n, 100n}], [KV{10n, 100n}])
  +ov1 = overlay_put(ov0, 6n, 55n)
  +ov2 = overlay_reset(overlay_delete(overlay_put(overlay_save(ov1), 6n, 99n), 10n))
  ov_reset_ok = Bool.and(
    maybe_nat_eq(overlay_get(ov2, 6n), Some{55n}),
    maybe_nat_eq(overlay_get(ov2, 10n), Some{100n}))
  +ov3 = overlay_done(overlay_put(overlay_put(overlay_put(overlay_save(ov2), 0n, 1n), 3n, 2n), 6n, 77n))
  +ch = overlay_changes(ov3)
  +ab_ch = account_block_changes(ov3)
  +mom_ch = momentum_changes(ov3)
  ov_patch_ok = Bool.and(
    patch_is_strictly_sorted(ch),
    Bool.and(
      Nat.is_eq(patch_count_key(ch, 6n), 1n),
      Bool.and(
        Bool.not(patch_has_key(ab_ch, 0n)),
        Bool.and(Bool.not(patch_has_key(mom_ch, 0n)), patch_has_key(mom_ch, 3n)))))
  # 2. VersionedStore: Add -> Add -> Pop restores frontier, hot cache, cleans patches
  +vs0 = vs_add(vs_empty(), [PPut{10n, 100n}])
  +vs1 = vs_add(vs0, [PPut{10n, 200n}, PDel{12n}])
  +vs2 = vs_pop(vs1)
  vs_ok = Bool.and(
    Nat.is_eq(vs_height(vs2), 1n),
    Bool.and(
      maybe_nat_eq(vs_frontier_get(vs2, 10n), Some{100n}),
      Bool.and(
        maybe_nat_eq(vs_hot_get(vs2, 10n), Some{100n}),
        Bool.and(
          maybe_nat_eq(vs_frontier_get(vs2, 12n), None{}),
          Bool.not(vs_has_patch_at(vs2, 2n))))))
  # 3. ChainCache: Put -> Delete(zero marker) -> Prune keeps ack baseline & other addr
  +c0 = cache_put(cache_put(cache_put(Nil{}, 1n, 2n, 10n), 1n, 5n, 20n), 2n, 3n, 99n)
  +c1 = cache_delete(c0, 1n, 8n)
  +c2 = cache_prune(c1, 1n, 5n)
  cache_ok = Bool.and(
    maybe_cache_val_eq(cache_find_value(c2, 1n, 5n), Some{CVal{20n}}),
    Bool.and(
      maybe_cache_val_eq(cache_find_value(c2, 1n, 8n), Some{CZero{}}),
      maybe_cache_val_eq(cache_find_value(c2, 2n, 3n), Some{CVal{99n}})))
  Bool.and(ov_reset_ok, Bool.and(ov_patch_ok, Bool.and(vs_ok, cache_ok)))

# =============================================================================
# 7. Pure Reference Models for FlatOverlay Refinement & Transaction Semantics
# =============================================================================

# Pure flat KV reference map (no tombstones: Put updates, Delete physically removes).
def ref_init(base: List<&2, KVEntry>, hot: List<&2, KVEntry>) -> List<&2, KVEntry>:
  List.append(&2, KVEntry, hot, base)

def ref_get(m: List<&2, KVEntry>, k: Nat) -> Maybe<&2, Nat>:
  store_get(m, k)

def apply_ref_op(m: List<&2, KVEntry>, op: OvOp) -> List<&2, KVEntry>:
  match op:
    case OpPut{k, v}:
      store_put(m, k, v)
    case OpDel{k}:
      store_delete(m, k)

def apply_ref_ops(ops: List<&2, OvOp>, m: List<&2, KVEntry>) -> List<&2, KVEntry>:
  match ops:
    case Nil{}:
      m
    case op <> rest:
      apply_ref_ops(rest, apply_ref_op(m, op))

# Arbitrary FlatOverlay transaction operation language & snapshot-stack reference model.
type TxOp is Data:
  TxPut{key: Nat, val: Nat}
  TxDel{key: Nat}
  TxSave{}
  TxReset{}
  TxDone{}

def overlay_tx_step(st: Overlay, op: TxOp) -> Overlay:
  match op:
    case TxPut{k, v}:
      overlay_put(st, k, v)
    case TxDel{k}:
      overlay_delete(st, k)
    case TxSave{}:
      overlay_save(st)
    case TxReset{}:
      overlay_reset(st)
    case TxDone{}:
      overlay_done(st)

def overlay_tx_run(txs: List<&2, TxOp>, st: Overlay) -> Overlay:
  match txs:
    case Nil{}:
      st
    case op <> rest:
      overlay_tx_run(rest, overlay_tx_step(st, op))

type RefTx is Data:
  RTx{cur: List<&2, KVEntry>, stack: List<&2, List<&2, KVEntry>>}

def ref_tx_init(base: List<&2, KVEntry>, hot: List<&2, KVEntry>) -> RefTx:
  RTx{ref_init(base, hot), Nil{}}

def ref_tx_get(r: RefTx, k: Nat) -> Maybe<&2, Nat>:
  match r:
    case RTx{cur, _}:
      ref_get(cur, k)

def ref_tx_reset(cur: List<&2, KVEntry>, stk: List<&2, List<&2, KVEntry>>) -> RefTx:
  match stk:
    case Nil{}:
      RTx{cur, Nil{}}
    case snap <> rest:
      RTx{snap, rest}

def ref_tx_done(cur: List<&2, KVEntry>, stk: List<&2, List<&2, KVEntry>>) -> RefTx:
  match stk:
    case Nil{}:
      RTx{cur, Nil{}}
    case _ <> rest:
      RTx{cur, rest}

def ref_tx_step(r: RefTx, op: TxOp) -> RefTx:
  match r op:
    case RTx{cur, stk} TxPut{k, v}:
      RTx{store_put(cur, k, v), stk}
    case RTx{cur, stk} TxDel{k}:
      RTx{store_delete(cur, k), stk}
    case RTx{+cur, stk} TxSave{}:
      RTx{cur, cur <> stk}
    case RTx{cur, stk} TxReset{}:
      ref_tx_reset(cur, stk)
    case RTx{cur, stk} TxDone{}:
      ref_tx_done(cur, stk)

def ref_tx_run(txs: List<&2, TxOp>, r: RefTx) -> RefTx:
  match txs:
    case Nil{}:
      r
    case op <> rest:
      ref_tx_run(rest, ref_tx_step(r, op))
