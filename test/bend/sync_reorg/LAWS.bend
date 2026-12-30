import Base
import ../common/arith.bend as Arith
import ./model.bend as M

# Phase 6 (`sync_reorg` — spec/09 §3.7, spec/02 §4.2, spec/08 §2.2) open universal consensus laws.
# 5 non-vacuous universal `law` theorems proved constructively in PROOF.bend
# (zero @unsafe, zero ?TODO, passing --check-only).

# =============================================================================
# Group 1: Stage-2 Parallel Pre-Verification vs Serial Equivalence (1-2)
# =============================================================================

# Law 1: Stage-2 parallel pre-verification + Stage-4 commit is bit-for-bit identical to serial verification,
# and every all-valid batch returns VOk at index len(xs).
law parallel_preverify_matches_serial:
  for +xs: List<&2, M.MomItem>
  {M.verify_batch_parallel(xs) == M.verify_batch_serial(xs) : M.VerifyRes}
  & ({M.all_items_valid(xs) == True{} : Bool} ->
     {M.verify_batch_parallel(xs) == M.VRes{List.length(&2, M.MomItem, xs), M.VOk{}} : M.VerifyRes})

# Law 2: Exact consensus error precedence: Stage-4 context check fires before Stage-2 hash/sig/pow errors
law parallel_error_precedence_context_before_crypto:
  for h_ok: Bool
  for s_ok: Bool
  for p_ok: Bool
  for st_ok: Bool
  for rest: List<&2, M.MomItem>
  {M.verify_batch_parallel(M.MItem{False{}, h_ok, s_ok, p_ok, st_ok} <> rest)
   == M.VRes{0n, M.VErrContext{}} : M.VerifyRes}

# =============================================================================
# Group 2: 30-Block Strict `>` Longest-Chain Reorg, FinalityWatermark & Rollback (3-4)
# =============================================================================

# Law 3: Complete iff characterization of `reorg_import` and `effective_reorg_cap` bounds:
#   - effective_reorg_cap(frontier, fin) <= 30 && <= frontier - fin
#   - ReorgOk iff fork_h <= frontier && depth <= 30 && depth <= frontier - fin
#       && frontier < fork_h + len(side) && side_batch_all_valid(side)
#   - fork_h > frontier OR depth > 30 OR depth > frontier - fin -> ReorgErrMisplaced (unchanged chain)
#   - valid depth <= effective_reorg_cap and fork_h + len(side) <= frontier -> ReorgErrInconclusive (unchanged chain)
#   - valid depth <= effective_reorg_cap, strictly longer, and side_batch_all_valid -> ReorgOk,
#       new tip height == fork_h + len(side), finalized preserved
law reorg_import_iff_spec:
  for +ch: List<&2, Nat>
  for +mp: List<&2, Nat>
  for +fin: Nat
  for +fork_h: Nat
  for +side: List<&2, M.SideBlock>
  for +origin_peer: Nat
  {Nat.is_le(M.effective_reorg_cap(List.length(&2, Nat, ch), fin), 30n) == True{} : Bool}
  & {Nat.is_le(M.effective_reorg_cap(List.length(&2, Nat, ch), fin), Nat.sub(List.length(&2, Nat, ch), fin)) == True{} : Bool}
  & {M.rstatus_ok(M.rres_status(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer)))
     == Bool.and(
          Nat.is_le(fork_h, List.length(&2, Nat, ch)),
          Bool.and(
            Nat.is_le(Nat.sub(List.length(&2, Nat, ch), fork_h), 30n),
            Bool.and(
              Nat.is_le(Nat.sub(List.length(&2, Nat, ch), fork_h), Nat.sub(List.length(&2, Nat, ch), fin)),
              Bool.and(
                Nat.is_lt(List.length(&2, Nat, ch), Nat.add(fork_h, List.length(&2, M.SideBlock, side))),
                M.side_batch_all_valid(side))))) : Bool}
  & ({Bool.or(
        Nat.is_lt(List.length(&2, Nat, ch), fork_h),
        Bool.or(
          Nat.is_lt(30n, Nat.sub(List.length(&2, Nat, ch), fork_h)),
          Nat.is_lt(Nat.sub(List.length(&2, Nat, ch), fin), Nat.sub(List.length(&2, Nat, ch), fork_h)))) == True{} : Bool}
     -> {M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer)
         == M.RRes{M.ReorgErrMisplaced{}, M.SChain{ch, mp, fin}} : M.ReorgRes})
  & ({Nat.is_le(fork_h, List.length(&2, Nat, ch)) == True{} : Bool}
     -> {Nat.is_le(Nat.sub(List.length(&2, Nat, ch), fork_h), M.effective_reorg_cap(List.length(&2, Nat, ch), fin)) == True{} : Bool}
     -> {Nat.is_le(Nat.add(fork_h, List.length(&2, M.SideBlock, side)), List.length(&2, Nat, ch)) == True{} : Bool}
     -> {M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer)
         == M.RRes{M.ReorgErrInconclusive{}, M.SChain{ch, mp, fin}} : M.ReorgRes})
  & ({Nat.is_le(fork_h, List.length(&2, Nat, ch)) == True{} : Bool}
     -> {Nat.is_le(Nat.sub(List.length(&2, Nat, ch), fork_h), M.effective_reorg_cap(List.length(&2, Nat, ch), fin)) == True{} : Bool}
     -> {Nat.is_lt(List.length(&2, Nat, ch), Nat.add(fork_h, List.length(&2, M.SideBlock, side))) == True{} : Bool}
     -> {M.side_batch_all_valid(side) == True{} : Bool}
     -> ({M.rres_status(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer)) == M.ReorgOk{} : M.ReorgStatus}
         & {M.schain_height(M.rres_chain(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer)))
            == Nat.add(fork_h, List.length(&2, M.SideBlock, side)) : Nat}
         & {M.schain_finalized(M.rres_chain(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer))) == fin : Nat}))

# Law 4: A failing side-chain batch atomically restores BOTH canonical chain and
# AccountPool mempool when its valid prefix does not strictly surpass frontier,
# and commits the winning prefix (preserving finalized height and returning
# ReorgErrSideInvalid) when its valid prefix strictly surpasses frontier.
law reorg_failed_side_batch_restores_canonical_and_mempool:
  for +ch: List<&2, Nat>
  for +mp: List<&2, Nat>
  for +fin: Nat
  for +fork_h: Nat
  for +side: List<&2, M.SideBlock>
  for +origin_peer: Nat
  for h_fork: {Nat.is_le(fork_h, List.length(&2, Nat, ch)) == True{} : Bool}
  for h_depth: {Nat.is_le(Nat.sub(List.length(&2, Nat, ch), fork_h), M.effective_reorg_cap(List.length(&2, Nat, ch), fin)) == True{} : Bool}
  for h_long: {Nat.is_lt(List.length(&2, Nat, ch), Nat.add(fork_h, List.length(&2, M.SideBlock, side))) == True{} : Bool}
  for h_bad: {M.side_batch_all_valid(side) == False{} : Bool}
  ({Nat.is_le(Nat.add(fork_h, M.side_valid_prefix_len(side)), List.length(&2, Nat, ch)) == True{} : Bool}
   -> {M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer)
       == M.RRes{M.ReorgErrSideInvalid{origin_peer}, M.SChain{ch, mp, fin}} : M.ReorgRes})
  & ({Nat.is_lt(List.length(&2, Nat, ch), Nat.add(fork_h, M.side_valid_prefix_len(side))) == True{} : Bool}
     -> ({M.rres_status(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer))
          == M.ReorgErrSideInvalid{origin_peer} : M.ReorgStatus}
         & {M.schain_height(M.rres_chain(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer)))
            == Nat.add(fork_h, M.side_valid_prefix_len(side)) : Nat}
         & {M.schain_finalized(M.rres_chain(M.reorg_import(M.SChain{ch, mp, fin}, fork_h, side, origin_peer)))
            == fin : Nat}))

# =============================================================================
# Group 3: Peer Quarantine & Session Penalty Attribution (5)
# =============================================================================

# Law 5: Complete peer penalty attribution spec:
#   - Failed side-chain import quarantines origin peer ONLY and never affects any other peer
#   - Rejected sync batch drops session origin ONLY and preserves every other connected peer
#   - Non-fault outcomes leave quarantine/session sets untouched
#   - Quarantine membership and session drop are idempotent
law peer_penalty_attribution_spec:
  for +qs: List<&2, Nat>
  for +cs: List<&2, Nat>
  for +peer: Nat
  for +other: Nat
  for +sc: M.SyncChain
  for +idx: Nat
  for +err: M.VerifyErr
  {M.nat_list_mem(M.quarantine_on_reorg_res(qs, M.RRes{M.ReorgErrSideInvalid{peer}, sc}), peer) == True{} : Bool}
  & ({Nat.is_eq(peer, other) == False{} : Bool}
     -> {M.nat_list_mem(M.quarantine_on_reorg_res(qs, M.RRes{M.ReorgErrSideInvalid{peer}, sc}), other)
         == M.nat_list_mem(qs, other) : Bool})
  & ({M.verify_err_eq(err, M.VOk{}) == False{} : Bool}
     -> ({M.nat_list_mem(M.drop_on_batch_rejected(cs, M.VRes{idx, err}, peer), peer) == False{} : Bool}
         & ({Nat.is_eq(peer, other) == False{} : Bool}
            -> {M.nat_list_mem(M.drop_on_batch_rejected(cs, M.VRes{idx, err}, peer), other)
                == M.nat_list_mem(cs, other) : Bool})))
  & {M.quarantine_on_reorg_res(qs, M.RRes{M.ReorgOk{}, sc}) == qs : List<&2, Nat>}
  & {M.quarantine_on_reorg_res(qs, M.RRes{M.ReorgErrMisplaced{}, sc}) == qs : List<&2, Nat>}
  & {M.quarantine_on_reorg_res(qs, M.RRes{M.ReorgErrInconclusive{}, sc}) == qs : List<&2, Nat>}
  & {M.drop_on_batch_rejected(cs, M.VRes{idx, M.VOk{}}, peer) == cs : List<&2, Nat>}
  & {M.nat_list_mem(M.quarantine_add_origin(M.quarantine_add_origin(qs, peer), peer), other)
     == M.nat_list_mem(M.quarantine_add_origin(qs, peer), other) : Bool}
  & {M.drop_session_origin(M.drop_session_origin(cs, peer), peer) == M.drop_session_origin(cs, peer) : List<&2, Nat>}
