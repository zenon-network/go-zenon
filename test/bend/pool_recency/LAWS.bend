import Base
import ../common/arith.bend as Arith
import ./model.bend as M

# Phase 2B Formal Laws (`pool_recency` — 8 consolidated non-vacuous universal laws matching spec/09 §3.3).
# Every claim here is open and must be constructively proven in PROOF.bend
# (zero @unsafe, zero ?TODO, passing both --check-only and Lean 4.34.0 --verdict).

# =============================================================================
# Subsystem 1: Mailbox & Embedded FIFO Sequencer (Laws 1-2)
# =============================================================================

# Law 1: Embedded FIFO sequencer specification:
#   - Enqueued embedded sends drain in exact FIFO insertion order from any synced cursor;
#   - SequencerPop advances the embedded cursor by exactly 1 and preserves numInserted
#     when non-empty, is a no-op when empty, and preserves all other addresses' cursors.
law sequencer_fifo_spec:
  for +hs: List<&2, Nat>
  for +ms: M.MailboxState
  for +addr: Nat
  for +other: Nat
  ({M.mbox_seq_cursor(ms, addr) == M.mbox_num_inserted(ms, addr) : Nat} ->
   {M.sequencer_drain(M.enqueue_embedded_sends(hs, ms, addr), addr) == hs : List<&2, Nat>})
  & ({Nat.is_lt(M.mbox_seq_cursor(ms, addr), M.mbox_num_inserted(ms, addr)) == True{} : Bool} ->
     {M.mbox_seq_cursor(M.sequencer_pop(ms, addr), addr) == 1n+M.mbox_seq_cursor(ms, addr) : Nat}
     & {M.mbox_num_inserted(M.sequencer_pop(ms, addr), addr) == M.mbox_num_inserted(ms, addr) : Nat})
  & ({Nat.is_lt(M.mbox_seq_cursor(ms, addr), M.mbox_num_inserted(ms, addr)) == False{} : Bool} ->
     {M.sequencer_pop(ms, addr) == ms : M.MailboxState})
  & ({Nat.is_eq(other, addr) == False{} : Bool} ->
     {M.mbox_seq_cursor(M.sequencer_pop(ms, addr), other) == M.mbox_seq_cursor(ms, other) : Nat})

# Law 2: Mailbox send/receive bookkeeping:
#   - ConfirmReceive deletes recipient pending [0x05], preserves permanent unreceived [0x04],
#     and leaves all other pending entries untouched;
#   - ConfirmReceive records the receiving header [0x06] in the SENDER's mailbox without
#     disturbing any other (addr, send_hash) entry (including recipient != sender);
#   - ConfirmSend to a non-embedded (user) address writes [0x04] & [0x05] and never
#     enqueues into the embedded FIFO sequencer or alters any sequencer front.
law mailbox_send_receive_bookkeeping:
  for +ms: M.MailboxState
  for +sender: Nat
  for +recipient: Nat
  for +send_hash: Nat
  for +recv_hash: Nat
  for +emb: Bool
  for +other_a: Nat
  for +other_h: Nat
  {M.mbox_is_pending(
     M.confirm_receive(M.confirm_send(ms, recipient, send_hash, emb), sender, recipient, send_hash, recv_hash),
     recipient, send_hash) == False{} : Bool}
  & {M.mbox_is_unreceived(
       M.confirm_receive(M.confirm_send(ms, recipient, send_hash, emb), sender, recipient, send_hash, recv_hash),
       recipient, send_hash) == True{} : Bool}
  & ({Bool.and(Nat.is_eq(other_a, recipient), Nat.is_eq(other_h, send_hash)) == False{} : Bool} ->
     {M.mbox_is_pending(
        M.confirm_receive(M.confirm_send(ms, recipient, send_hash, emb), sender, recipient, send_hash, recv_hash),
        other_a, other_h) ==
      M.mbox_is_pending(M.confirm_send(ms, recipient, send_hash, emb), other_a, other_h) : Bool})
  & {M.mbox_get_recv_hdr(
       M.confirm_receive(ms, sender, recipient, send_hash, recv_hash),
       sender, send_hash) == Some{recv_hash} : Maybe<&2, Nat>}
  & ({Bool.and(Nat.is_eq(other_a, sender), Nat.is_eq(other_h, send_hash)) == False{} : Bool} ->
     {M.mbox_get_recv_hdr(
        M.confirm_receive(ms, sender, recipient, send_hash, recv_hash),
        other_a, other_h) ==
      M.mbox_get_recv_hdr(ms, other_a, other_h) : Maybe<&2, Nat>})
  & {M.mbox_is_unreceived(M.confirm_send(ms, recipient, send_hash, False{}), recipient, send_hash) == True{} : Bool}
  & {M.mbox_is_pending(M.confirm_send(ms, recipient, send_hash, False{}), recipient, send_hash) == True{} : Bool}
  & {M.mbox_num_inserted(M.confirm_send(ms, recipient, send_hash, False{}), other_a) ==
     M.mbox_num_inserted(ms, other_a) : Nat}
  & {M.sequencer_front(M.confirm_send(ms, recipient, send_hash, False{}), other_a) ==
     M.sequencer_front(ms, other_a) : Maybe<&2, Nat>}

# =============================================================================
# Subsystem 2: Acknowledgement Recency — Issue #227 (Laws 3-4)
# =============================================================================

# Law 3: Model-level exact iff characterization of Issue #227 acknowledgement recency
# (production Rule 5b is documented in test/bend/pool_recency_test.go):
#   - recency_check rejects iff dp && !is_emb && ma != frontier && (!hh_mem(canon, ma) || ma.h < min_ack_height);
#   - distinguishes RecencyErrMissing (non-canonical) vs RecencyErrStale (canonical & ma.h < min_ack_height);
#   - every activated spork enforced at or before frontier.h bounds min_ack_height from below,
#     while unactivated sporks and future-enforcement sporks (> frontier.h) never raise min_ack_height.
law recency_check_iff_spec:
  for +dp: Bool
  for +frontier: M.HashHeight
  for +canon: List<&2, M.HashHeight>
  for +sporks: List<&2, M.SporkRec>
  for +is_emb: Bool
  for +ma: M.HashHeight
  for +eh: Nat
  {Bool.not(M.recency_is_ok(M.recency_check(M.RecReq{dp, frontier, canon, sporks}, is_emb, ma))) ==
   Bool.and(dp,
     Bool.and(Bool.not(is_emb),
       Bool.and(Bool.not(M.hh_eq(ma, frontier)),
         Bool.or(Bool.not(M.hh_mem(canon, ma)),
                 Nat.is_lt(M.hh_height(ma), M.min_ack_height(sporks, M.hh_height(frontier))))))) : Bool}
  & {M.recency_verdict_eq(M.recency_check(M.RecReq{dp, frontier, canon, sporks}, is_emb, ma), M.RecencyErrMissing{}) ==
     Bool.and(dp,
       Bool.and(Bool.not(is_emb),
         Bool.and(Bool.not(M.hh_eq(ma, frontier)),
           Bool.not(M.hh_mem(canon, ma))))) : Bool}
  & {M.recency_verdict_eq(M.recency_check(M.RecReq{dp, frontier, canon, sporks}, is_emb, ma), M.RecencyErrStale{}) ==
     Bool.and(dp,
       Bool.and(Bool.not(is_emb),
         Bool.and(Bool.not(M.hh_eq(ma, frontier)),
           Bool.and(M.hh_mem(canon, ma),
             Nat.is_lt(M.hh_height(ma), M.min_ack_height(sporks, M.hh_height(frontier))))))) : Bool}
  & ({M.spork_mem(sporks, M.Spork{True{}, eh}) == True{} : Bool} ->
     {Nat.is_le(eh, M.hh_height(frontier)) == True{} : Bool} ->
     {Nat.is_le(eh, M.min_ack_height(sporks, M.hh_height(frontier))) == True{} : Bool})
  & {M.min_ack_height(M.Spork{False{}, eh} <> sporks, M.hh_height(frontier)) ==
     M.min_ack_height(sporks, M.hh_height(frontier)) : Nat}
  & ({Nat.is_lt(M.hh_height(frontier), eh) == True{} : Bool} ->
     {M.min_ack_height(M.Spork{True{}, eh} <> sporks, M.hh_height(frontier)) ==
      M.min_ack_height(sporks, M.hh_height(frontier)) : Nat})

# Law 4: Filtering an uncommitted chain preserves exact partition, keeps only passing blocks,
# and upon the first failing block evicts BOTH that block AND all higher-height descendants.
law recency_evicts_failing_block_and_descendants:
  for +req: M.RecencyReq
  for +blocks: List<&2, M.PoolBlock>
  for +prefix: List<&2, M.PoolBlock>
  for +bad: M.PoolBlock
  for +desc: List<&2, M.PoolBlock>
  {List.append(&2, M.PoolBlock,
     M.evict_kept(M.filter_uncommitted_recency(blocks, req)),
     M.evict_evicted(M.filter_uncommitted_recency(blocks, req))) == blocks : List<&2, M.PoolBlock>}
  & {M.all_recency_ok(M.evict_kept(M.filter_uncommitted_recency(blocks, req)), req) == True{} : Bool}
  & ({M.all_recency_ok(prefix, req) == True{} : Bool} ->
     {M.recency_is_ok(M.recency_check(req, M.pb_is_embedded(bad), M.pb_ma(bad))) == False{} : Bool} ->
     {M.filter_uncommitted_recency(List.append(&2, M.PoolBlock, prefix, bad <> desc), req) ==
      M.EvictOut{prefix, bad <> desc} : M.EvictRes})

# =============================================================================
# Subsystem 3: AccountPool (Laws 5-8)
# =============================================================================

# Law 5: Uncommitted fork priority is a strict total order (irreflexive, asymmetric,
# transitive, and connex across all distinct-hash blocks), and on equal price-to-base-plasma
# ratios breaks ties strictly in favor of the SMALLER block hash (<), opposite to ContentSelector (>).
law pool_priority_order_and_tiebreak:
  for +a: M.PoolBlock
  for +b: M.PoolBlock
  for +c: M.PoolBlock
  {M.fork_beats(a, a) == False{} : Bool}
  & ({M.fork_beats(a, b) == True{} : Bool} ->
     {M.fork_beats(b, a) == False{} : Bool})
  & ({M.fork_beats(a, b) == True{} : Bool} ->
     {M.fork_beats(b, c) == True{} : Bool} ->
     {M.fork_beats(a, c) == True{} : Bool})
  & ({Nat.is_eq(M.pb_hash(a), M.pb_hash(b)) == False{} : Bool} ->
     {Bool.or(M.fork_beats(a, b), M.fork_beats(b, a)) == True{} : Bool})
  & ({Nat.mul(M.pb_price_num(a), M.pb_base(b)) == Nat.mul(M.pb_price_num(b), M.pb_base(a)) : Nat} ->
     {Nat.is_lt(M.pb_hash(a), M.pb_hash(b)) == True{} : Bool} ->
     {M.fork_beats(a, b) == True{} : Bool}
     & {M.fork_beats(b, a) == False{} : Bool})

# Law 6: Embedded contract blocks with non-zero ChangesHash can never be replaced
# by any uncommitted fork in AccountPool.Add, regardless of incoming price/hash.
law pool_embedded_changes_hash_immutable:
  for +ch: Nat
  for +chash: Nat
  for +prefix: List<&2, M.PoolBlock>
  for +existing: M.PoolBlock
  for +higher: List<&2, M.PoolBlock>
  for +incoming: M.PoolBlock
  for hemb: {M.pb_is_embedded(existing) == True{} : Bool}
  for hnz: {Nat.is_gt(M.pb_changes_hash(existing), 0n) == True{} : Bool}
  {M.pool_can_replace_fork(existing, incoming) == False{} : Bool}
  & ({M.chain_contiguous(prefix, ch, chash) == True{} : Bool} ->
     {M.pb_height(existing) == 1n+M.chain_tip_height(prefix, ch) : Nat} ->
     {M.pb_height(incoming) == M.pb_height(existing) : Nat} ->
     {M.pb_prev_hash(incoming) == M.chain_tip_hash(prefix, chash) : Nat} ->
     {Nat.is_eq(M.pb_hash(incoming), M.pb_hash(existing)) == False{} : Bool} ->
     {M.pool_add(
        M.APool{ch, chash, List.append(&2, M.PoolBlock, prefix, existing <> higher)},
        incoming) ==
      M.PAddRes{
        M.PoolRejectedFork{},
        M.APool{ch, chash, List.append(&2, M.PoolBlock, prefix, existing <> higher)}} : M.PoolAddRes})

# Law 7: ForceAdd on same (Hash, Height) with unequal bytes replaces the block
# authoritatively and replays every contiguous higher uncommitted block on top.
law force_add_replaces_unequal_bytes_and_replays_higher:
  for +ch: Nat
  for +chash: Nat
  for +prefix: List<&2, M.PoolBlock>
  for +existing: M.PoolBlock
  for +higher: List<&2, M.PoolBlock>
  for +incoming: M.PoolBlock
  for hcp: {M.chain_contiguous(prefix, ch, chash) == True{} : Bool}
  for heh: {M.pb_height(existing) == 1n+M.chain_tip_height(prefix, ch) : Nat}
  for hep: {M.pb_prev_hash(existing) == M.chain_tip_hash(prefix, chash) : Nat}
  for hch: {M.chain_contiguous(higher, M.pb_height(existing), M.pb_hash(existing)) == True{} : Bool}
  for hih: {M.pb_height(incoming) == M.pb_height(existing) : Nat}
  for hip: {M.pb_prev_hash(incoming) == M.pb_prev_hash(existing) : Nat}
  for hihash: {M.pb_hash(incoming) == M.pb_hash(existing) : Nat}
  for hneq: {Nat.is_eq(M.pb_bytes_tag(incoming), M.pb_bytes_tag(existing)) == False{} : Bool}
  {M.pool_force_add(
     M.APool{ch, chash, List.append(&2, M.PoolBlock, prefix, existing <> higher)},
     incoming) ==
   M.PAddRes{
     M.PoolReplaced{},
     M.APool{ch, chash, List.append(&2, M.PoolBlock, prefix, incoming <> higher)}} : M.PoolAddRes}
  & {M.pool_get_by_height(
       M.padd_pool(M.pool_force_add(
         M.APool{ch, chash, List.append(&2, M.PoolBlock, prefix, existing <> higher)},
         incoming)),
       M.pb_height(existing)) == Some{incoming} : Maybe<&2, M.PoolBlock>}

# Law 8: Competing non-embedded uncommitted fork replaces existing block and truncates
# higher descendants on strictly higher price ratio, and is rejected on strictly lower ratio.
law pool_fork_higher_ratio_replaces_and_truncates_higher:
  for +ch: Nat
  for +chash: Nat
  for +prefix: List<&2, M.PoolBlock>
  for +existing: M.PoolBlock
  for +higher: List<&2, M.PoolBlock>
  for +incoming: M.PoolBlock
  for hcp: {M.chain_contiguous(prefix, ch, chash) == True{} : Bool}
  for heh: {M.pb_height(existing) == 1n+M.chain_tip_height(prefix, ch) : Nat}
  for hih: {M.pb_height(incoming) == M.pb_height(existing) : Nat}
  for hip: {M.pb_prev_hash(incoming) == M.chain_tip_hash(prefix, chash) : Nat}
  for hne: {Nat.is_eq(M.pb_hash(incoming), M.pb_hash(existing)) == False{} : Bool}
  for husr: {M.pb_is_embedded(existing) == False{} : Bool}
  ({Nat.is_gt(Nat.mul(M.pb_price_num(incoming), M.pb_base(existing)),
              Nat.mul(M.pb_price_num(existing), M.pb_base(incoming))) == True{} : Bool} ->
   {M.pool_add(
      M.APool{ch, chash, List.append(&2, M.PoolBlock, prefix, existing <> higher)},
      incoming) ==
    M.PAddRes{
      M.PoolReplaced{},
      M.APool{ch, chash, List.append(&2, M.PoolBlock, prefix, [incoming])}} : M.PoolAddRes})
  & ({Nat.is_lt(Nat.mul(M.pb_price_num(incoming), M.pb_base(existing)),
                Nat.mul(M.pb_price_num(existing), M.pb_base(incoming))) == True{} : Bool} ->
     {M.pool_add(
        M.APool{ch, chash, List.append(&2, M.PoolBlock, prefix, existing <> higher)},
        incoming) ==
      M.PAddRes{
        M.PoolRejectedFork{},
        M.APool{ch, chash, List.append(&2, M.PoolBlock, prefix, existing <> higher)}} : M.PoolAddRes})
