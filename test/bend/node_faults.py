#!/usr/bin/env python3
"""Go `-overlay` fault injector and strict `bend-diff:` judge for go-zenon-v1.

Implements Step 5 of spec/09-BEND-FORMAL-VERIFICATION.md:
- Generates transient mutated Go files under `test/bend/.scratch/` and passes
  them via `go test -tags bendrules -overlay <map.json>` with `BEND_RANDOM=0`.
- Production Go source files are NEVER modified on disk.
- Parses stdout strictly per spec/09 §4.2:
    * `bend-diff: <scenario>: the node and the model disagree`
        `node:  <node trace line>`
        `model: <model trace line>`
    * `bend-check: <scenario> step <idx>: <details>`
    * `bend-unreadable: <scenario>: the call could not be read back: <reason>`
      (any `bend-unreadable:` or `?` unreadable marker => ERROR, never caught!)
- Build failures or unexpected crashes => ERROR, never caught.
"""

import argparse
import dataclasses
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
from typing import Dict, List, Optional, Tuple


DIFF_RE = re.compile(
    r"bend-diff:\s*([^:\n]+?):\s*the node and the model disagree"
)
NODE_LINE_RE = re.compile(r"^\s*node:\s*(.+)$")
MODEL_LINE_RE = re.compile(r"^\s*model:\s*(.+)$")
CHECK_RE = re.compile(r"bend-check:\s*([^\s:]+)\s+step\s+(\d+):\s*(.+)")
UNREADABLE_RE = re.compile(
    r"bend-unreadable:\s*([^:\n]+?):\s*the call could not be read back:\s*(.+)"
)
BUILD_FAIL_RE = re.compile(r"\[build failed\]|\[setup failed\]|cannot find package")


@dataclasses.dataclass(frozen=True)
class NodeFault:
    name: str
    suite: str
    file_rel: str
    replacements: Tuple[Tuple[str, str], ...]
    go_pkg: str
    test_regex: str
    description: str
    expected_scenario_substr: Optional[str] = None


NODE_FAULTS: Dict[str, List[NodeFault]] = {
    "arith_abi": [
        NodeFault(
            name="u256-add-drop-carry",
            suite="arith_abi",
            file_rel="internal/common/uint256.go",
            replacements=(
                (
                    "sum[1], carry = bits.Add64(u[1], v[1], carry)",
                    "sum[1], carry = bits.Add64(u[1], v[1], 0)",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="TestBendArithABI",
            description="Drop carry propagation from limb 0 into limb 1 in Uint256.Add",
        ),
        NodeFault(
            name="floor-div-uses-trunc",
            suite="arith_abi",
            file_rel="internal/common/uint256.go",
            replacements=(
                (
                    "\tq := a / b\n\tif a%b < 0 {\n\t\tq--\n\t}\n\treturn q, nil",
                    "\treturn a / b, nil",
                ),
                (
                    "\treturn new(big.Int).Div(a, b), nil",
                    "\treturn new(big.Int).Quo(a, b), nil",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="TestBendArithABI",
            description="Replace FloorDivInt64/FloorDivBig with truncating division",
        ),
        NodeFault(
            name="abi-aliasing-budget-disabled",
            suite="arith_abi",
            file_rel="internal/codec/abi/unpack.go",
            replacements=(
                (
                    "if elemLen > len(output)-decoded {\n\t\t\t\treturn nil, ErrAliasedDynamicElements\n\t\t\t}",
                    "if false && elemLen > len(output)-decoded {\n\t\t\t\treturn nil, ErrAliasedDynamicElements\n\t\t\t}",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="TestBendArithABI",
            description="Disable Issue #269 cumulative decoded byte-budget guard in forEachUnpack",
        ),
        NodeFault(
            name="abi-bool-skip-high-zero-check",
            suite="arith_abi",
            file_rel="internal/codec/abi/unpack.go",
            replacements=(
                (
                    "for i := 0; i < 31; i++ {\n\t\tif word[i] != 0 {\n\t\t\treturn false, ErrInvalidBool\n\t\t}\n\t}",
                    "for i := 0; i < 0; i++ {\n\t\tif word[i] != 0 {\n\t\t\treturn false, ErrInvalidBool\n\t\t}\n\t}",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="TestBendArithABI",
            description="Skip upper 31 zero-byte validation in ABI readBool (Quirk 3)",
        ),
    ],
    "storage_overlay": [
        NodeFault(
            name="overlay-get-skip-deleted-tombstone",
            suite="storage_overlay",
            file_rel="internal/storage/overlay.go",
            replacements=(
                (
                    "\tif entry, ok := o.entries[string(key)]; ok {\n"
                    "\t\tif entry.Deleted {\n"
                    "\t\t\treturn nil, false, nil\n"
                    "\t\t}\n"
                    "\t\treturn cloneBytes(entry.Value), true, nil\n"
                    "\t}",
                    "\tif entry, ok := o.entries[string(key)]; ok && !entry.Deleted {\n"
                    "\t\treturn cloneBytes(entry.Value), true, nil\n"
                    "\t}",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendStorageOverlay$",
            description="Skip Deleted tombstone flag in FlatOverlay.Get so reads fall through to hot/base",
        ),
        NodeFault(
            name="overlay-reset-rewinds-to-zero",
            suite="storage_overlay",
            file_rel="internal/storage/overlay.go",
            replacements=(
                (
                    "\tfor i := len(o.undoLog) - 1; i >= cp.undoPos; i-- {",
                    "\tfor i := len(o.undoLog) - 1; i >= 0; i-- {",
                ),
                (
                    "\to.undoLog = o.undoLog[:cp.undoPos]",
                    "\to.undoLog = o.undoLog[:0]",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendStorageOverlay$",
            description="Rewind undoLog to 0 instead of cp.undoPos on FlatOverlay.Reset, wiping pre-Save writes",
        ),
        NodeFault(
            name="overlay-changes-unsorted",
            suite="storage_overlay",
            file_rel="internal/storage/overlay.go",
            replacements=(
                (
                    "func (o *FlatOverlay) Changes() *Patch {\n"
                    "\tif len(o.entries) == 0 {\n"
                    "\t\treturn NewPatch()\n"
                    "\t}\n"
                    "\tordered := make([]PatchEntry, 0, len(o.entries))\n"
                    "\tfor k, e := range o.entries {\n"
                    "\t\tpe := PatchEntry{\n"
                    "\t\t\tKey:     []byte(k),\n"
                    "\t\t\tDeleted: e.Deleted,\n"
                    "\t\t}\n"
                    "\t\tif !e.Deleted {\n"
                    "\t\t\tpe.Value = cloneBytes(e.Value)\n"
                    "\t\t}\n"
                    "\t\tordered = append(ordered, pe)\n"
                    "\t}\n"
                    "\tslices.SortFunc(ordered, func(a, b PatchEntry) int {\n"
                    "\t\treturn bytes.Compare(a.Key, b.Key)\n"
                    "\t})\n"
                    "\treturn newPreorderedPatch(ordered)\n"
                    "}",
                    "func (o *FlatOverlay) Changes() *Patch {\n"
                    "\tif len(o.entries) == 0 {\n"
                    "\t\treturn NewPatch()\n"
                    "\t}\n"
                    "\tordered := make([]PatchEntry, 0, len(o.entries))\n"
                    "\tfor k, e := range o.entries {\n"
                    "\t\tpe := PatchEntry{\n"
                    "\t\t\tKey:     []byte(k),\n"
                    "\t\t\tDeleted: e.Deleted,\n"
                    "\t\t}\n"
                    "\t\tif !e.Deleted {\n"
                    "\t\t\tpe.Value = cloneBytes(e.Value)\n"
                    "\t\t}\n"
                    "\t\tordered = append(ordered, pe)\n"
                    "\t}\n"
                    "\treturn newPreorderedPatch(ordered)\n"
                    "}",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendStorageOverlay$",
            description="Omit canonical ascending key sort in FlatOverlay.Changes",
        ),
        NodeFault(
            name="cache-prune-deletes-baseline",
            suite="storage_overlay",
            file_rel="internal/chain/cache/cache.go",
            replacements=(
                (
                    "\tpruneCount := len(found) - 1",
                    "\tpruneCount := len(found)",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendStorageOverlay$",
            description="Off-by-one pruneCount := len(found) in pruneAccountCache deletes newest baseline <= ackHeight",
        ),
        NodeFault(
            name="cache-extractor-delete-omits-zero-marker",
            suite="storage_overlay",
            file_rel="internal/chain/cache/extractor.go",
            replacements=(
                (
                    "\te.out.Put(cacheKey, []byte{})",
                    "\te.out.Delete(cacheKey)",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendStorageOverlay$",
            description="Emit tombstone Delete instead of empty-slice zero-marker in cacheExtractor.Delete",
        ),
    ],
    "plasma": [
        NodeFault(
            name="dp-step-down-uses-trunc",
            suite="plasma",
            file_rel="internal/pow/dynamic_plasma.go",
            replacements=(
                (
                    "\t\tm1 := negFloorDivMag128(numHi, numLo, target)",
                    "\t\tm1, _ := bits.Div64(numHi, numLo, target)",
                ),
                (
                    "\t\tdeltaMag := negFloorDivMag64(m1, denom)",
                    "\t\tdeltaMag := m1 / denom",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendPlasma$",
            description="Replace Euclidean FloorDiv with truncating division in NextResourcePrice stalling negative step-down",
        ),
        NodeFault(
            name="pow-legacy-uses-unsigned-target",
            suite="plasma",
            file_rel="internal/pow/pow.go",
            replacements=(
                (
                    "\tif difficulty < (1 << 63) {",
                    "\tif true || difficulty < (1 << 63) {",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendPlasma$",
            description="Bypass PR #346 signed wrap in GetTargetByDifficultyLegacy for D >= 2^63",
        ),
        NodeFault(
            name="dp-valid-price-uses-strict-gt",
            suite="plasma",
            file_rel="internal/pow/dynamic_plasma.go",
            replacements=(
                (
                    "\treturn lhs.Cmp(rhs) >= 0",
                    "\treturn lhs.Cmp(rhs) > 0",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendPlasma$",
            description="Use strict > instead of >= in ValidPrice rejecting exact-threshold blocks",
        ),
        NodeFault(
            name="dp-compute-base-plasma-drops-remainder",
            suite="plasma",
            file_rel="internal/pow/dynamic_plasma.go",
            replacements=(
                (
                    "\treturn bf, basePlasma - bf",
                    "\tnumW, _ := p.Mul(common.FromUint64(basePlasma))\n"
                    "\tbwU256, _, _ := numW.DivMod(denom)\n"
                    "\tbw, _ := bwU256.Uint64()\n"
                    "\treturn bf, bw",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendPlasma$",
            description="Floor baseWork independently in ComputeBasePlasma dropping rounding remainder (B_F + B_W < B)",
        ),
    ],
    "pool_recency": [
        NodeFault(
            name="pool-tiebreak-prefers-larger-hash",
            suite="pool_recency",
            file_rel="internal/chain/account_pool.go",
            replacements=(
                (
                    "\tif bytes.Compare(incoming.Hash[:], existing.Hash[:]) < 0 {",
                    "\tif bytes.Compare(incoming.Hash[:], existing.Hash[:]) > 0 {",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendPoolRecency$",
            description="Flip uncommitted fork priority tie-breaker in AccountPool to prefer larger hash instead of strictly smaller hash",
        ),
        NodeFault(
            name="recency-allows-stale-spork-ack",
            suite="pool_recency",
            file_rel="internal/chain/recency.go",
            replacements=(
                (
                    "\tif ma.Height < r.minAckHeight {",
                    "\tif false && ma.Height < r.minAckHeight {",
                ),
                # Rule 5b (historical enforced-spork set) rejects every ack the
                # Rule 5 height check rejects once M's spork state is resolved,
                # so both stale verdicts must be disabled for a stale ack to pass.
                (
                    "\t\tif !allActive {",
                    "\t\tif false && !allActive {",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendPoolRecency$",
            description="Disable both Issue #227 ErrABMAStale checks (Rule 5 height, Rule 5b historical spork set) in AcknowledgementRequirement.CheckAcknowledgement allowing acks predating enforced sporks",
        ),
        NodeFault(
            name="sequencer-pop-skips-two",
            suite="pool_recency",
            file_rel="internal/chain/account_store.go",
            replacements=(
                (
                    "\tif err := s.SetSequencerCursor(cursor + 1); err != nil {",
                    "\tif err := s.SetSequencerCursor(cursor + 2); err != nil {",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendPoolRecency$",
            description="Advance embedded FIFO sequencer cursor by +2 instead of +1 in AccountStore.SequencerPopFront",
        ),
    ],
    "elections_index": [
        NodeFault(
            name="index-forgets-old-pillar-on-redelegate",
            suite="elections_index",
            file_rel="internal/chain/delegation_index.go",
            replacements=(
                (
                    "\t\tif oldAP, ok := idx.activePillars[oldPillar]; ok && !bal.IsZero() {",
                    "\t\tif oldAP, ok := idx.activePillars[oldPillar]; ok && !bal.IsZero() && !present {",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendElectionsIndex$",
            description="Skip subtracting backer ZNN balance from old active pillar weight on re-delegation in DelegationIndex.setDelegationLocked",
        ),
        NodeFault(
            name="tick-1-uses-tick-formula",
            suite="elections_index",
            file_rel="internal/consensus/election/ticker.go",
            replacements=(
                (
                    "\tif tick == 0 || tick == 1 {",
                    "\tif tick == 0 {",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendElectionsIndex$",
            description="Drop tick == 1 special case in Ticker.GenProofTime so tick 1 computes GenesisTs + 0 instead of GenesisTs + 1",
        ),
        NodeFault(
            name="compound-divides-by-288-when-partial",
            suite="elections_index",
            file_rel="internal/consensus/points/points.go",
            replacements=(
                (
                    "\tdivisor := common.FromUint64(numPresent)",
                    "\tdivisor := common.FromUint64(s.ticker.TicksPerEpoch())",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendElectionsIndex$",
            description="Divide partial-epoch accumulated weights by TicksPerEpoch() (288) instead of numPresent in PointStore.GetCompoundPoint",
        ),
        NodeFault(
            name="finality-watermark-ignored",
            suite="elections_index",
            file_rel="internal/consensus/engine/seam.go",
            replacements=(
                (
                    "func EffectiveMaxReorgDepth(frontierHeight, finalizedHeight uint64) uint64 {\n"
                    "\tif frontierHeight <= finalizedHeight {\n"
                    "\t\treturn 0\n"
                    "\t}\n"
                    "\tgap := frontierHeight - finalizedHeight\n"
                    "\tif gap < LegacyMaxReorgDepth {\n"
                    "\t\treturn gap\n"
                    "\t}\n"
                    "\treturn LegacyMaxReorgDepth\n"
                    "}",
                    "func EffectiveMaxReorgDepth(frontierHeight, finalizedHeight uint64) uint64 {\n"
                    "\t_, _ = frontierHeight, finalizedHeight\n"
                    "\treturn LegacyMaxReorgDepth\n"
                    "}",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendElectionsIndex$",
            description="Ignore finalizedHeight in EffectiveMaxReorgDepth and return LegacyMaxReorgDepth unconditionally",
        ),
    ],
    "ledger": [
        NodeFault(
            name="ledger-overspend-allowed",
            suite="ledger",
            file_rel="internal/vm/supervisor/vm.go",
            replacements=(
                (
                    "\tif bal.Cmp(block.Amount) < 0 {\n"
                    "\t\treturn vmerr.ErrInsufficientBalance\n"
                    "\t}\n"
                    "\treturn ctx.SubBalance(block.TokenStandard, block.Amount)",
                    "\tif bal.Cmp(block.Amount) < 0 {\n"
                    "\t\treturn ctx.GetAccountStore().SetBalance(block.TokenStandard, common.ZeroUint256())\n"
                    "\t}\n"
                    "\treturn ctx.SubBalance(block.TokenStandard, block.Amount)",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendLedger$",
            description="Bypass ErrInsufficientBalance in VM.ApplyTransfer clamping balance to 0 and permitting overspend",
        ),
        NodeFault(
            name="ledger-receive-twice-allowed",
            suite="ledger",
            file_rel="internal/vm/verifier/account_block.go",
            replacements=(
                (
                    "\tif received {\n"
                    "\t\treturn nil, vmerr.ErrABFromBlockAlreadyReceived\n"
                    "\t}",
                    "\tif false && received {\n"
                    "\t\treturn nil, vmerr.ErrABFromBlockAlreadyReceived\n"
                    "\t}",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendLedger$",
            description="Bypass IsReceived(FromBlockHash) guard in accountBlockVerifier.fromHash allowing double receive",
        ),
        NodeFault(
            name="ledger-receiver-mismatch-allowed-post-gate",
            suite="ledger",
            file_rel="internal/vm/vmerr/gates.go",
            replacements=(
                (
                    "func AllowReceiverMismatch(chainID, frontierHeight uint64) bool {\n"
                    "\treturn chainID == 1 && frontierHeight < ReceiverMismatchEnforcementHeight\n"
                    "}",
                    "func AllowReceiverMismatch(chainID, frontierHeight uint64) bool {\n"
                    "\t_, _ = chainID, frontierHeight\n"
                    "\treturn true\n"
                    "}",
                ),
                (
                    "func AllowReceiverMismatchWithParams(params *common.ProtocolParams, frontierHeight uint64) bool {\n"
                    "\tif params == nil {\n"
                    "\t\treturn AllowReceiverMismatch(1, frontierHeight)\n"
                    "\t}\n"
                    "\treturn !params.IsReceiverMismatchEnforced(frontierHeight)\n"
                    "}",
                    "func AllowReceiverMismatchWithParams(params *common.ProtocolParams, frontierHeight uint64) bool {\n"
                    "\t_, _ = params, frontierHeight\n"
                    "\treturn true\n"
                    "}",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendLedger$",
            description="Return true unconditionally in AllowReceiverMismatch/AllowReceiverMismatchWithParams allowing wrong addressee post-10,109,240",
        ),
        NodeFault(
            name="ledger-embedded-refund-deposit-blocked",
            suite="ledger",
            file_rel="internal/vm/supervisor/vm.go",
            replacements=(
                (
                    "\tif refundActive &&\n"
                    "\t\ttypes.IsEmbeddedAddress(sendBlock.Address) &&\n"
                    "\t\ttypes.IsEmbeddedAddress(sendBlock.ToAddress) &&\n"
                    "\t\tlen(sendBlock.Data) == 0 {",
                    "\tif false && refundActive &&\n"
                    "\t\ttypes.IsEmbeddedAddress(sendBlock.Address) &&\n"
                    "\t\ttypes.IsEmbeddedAddress(sendBlock.ToAddress) &&\n"
                    "\t\tlen(sendBlock.Data) == 0 {",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendLedger$",
            description="Disable Step 2 post-EmbeddedRefundSpork contract-to-contract empty-data deposit fast-path in GenerateEmbeddedReceive",
        ),
        NodeFault(
            name="ledger-burn-recovery-height-off-by-one",
            suite="ledger",
            file_rel="internal/vm/verifier/recovery.go",
            replacements=(
                (
                    "\treturn earliest, found, nil",
                    "\tif found {\n"
                    "\t\treturn earliest + 1, true, nil\n"
                    "\t}\n"
                    "\treturn earliest, found, nil",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendLedger$",
            description="Return earliest + 1 instead of earliest in EmbeddedRefundRecoveryHeightWithChecker binary search",
        ),
    ],
    "rewards": [
        NodeFault(
            name="sentinel-uptime-allows-exact-90pct",
            suite="rewards",
            file_rel="internal/vm/contracts/sentinel/storage.go",
            replacements=(
                (
                    "\treturn epochDur*minUptimePct < activeDur*100",
                    "\treturn epochDur*minUptimePct <= activeDur*100",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendRewards$",
            description="Relax strict > 90% sentinel uptime check to >= 90% in IsEligibleForEpoch so exact 77,760s qualifies",
        ),
        NodeFault(
            name="pillar-zero-backer-drops-togive",
            suite="rewards",
            file_rel="internal/vm/contracts/pillar/update.go",
            replacements=(
                (
                    "\t\tif backersTotalBig.Sign() == 0 {\n"
                    "\t\t\tpillarShareBig.Add(pillarShareBig, toGiveBig)",
                    "\t\tif backersTotalBig.Sign() == 0 {\n"
                    "\t\t\t_ = toGiveBig",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendRewards$",
            description="Drop zero-backer fallback crediting toGive to RewardWithdrawAddress in settlePillarEpoch",
        ),
        NodeFault(
            name="pillar-epoch-terms-overwrites-unsettled",
            suite="rewards",
            file_rel="internal/vm/contracts/pillar/methods.go",
            replacements=(
                (
                    "\treturn SavePillarEpochTerms(ctx, &PillarEpochTerms{\n"
                    "\t\tName:                         info.Name,\n"
                    "\t\tEffectiveEpoch:               currentEpoch + 1,\n"
                    "\t\tGiveBlockRewardPercentage:    newGiveBlock,\n"
                    "\t\tGiveDelegateRewardPercentage: newGiveDelegate,\n"
                    "\t})",
                    "\treturn SavePillarEpochTerms(ctx, &PillarEpochTerms{\n"
                    "\t\tName:                         info.Name,\n"
                    "\t\tEffectiveEpoch:               currentEpoch,\n"
                    "\t\tGiveBlockRewardPercentage:    newGiveBlock,\n"
                    "\t\tGiveDelegateRewardPercentage: newGiveDelegate,\n"
                    "\t})",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendRewards$",
            description="Set EffectiveEpoch = currentEpoch instead of currentEpoch + 1 in recordUpdatedEpochTerms overwriting unsettled epoch",
        ),
        NodeFault(
            name="collect-reward-keeps-deposit",
            suite="rewards",
            file_rel="internal/vm/abi_common/methods.go",
            replacements=(
                (
                    "\tif err := DeleteRewardDeposit(ctx, sendBlock.Address); err != nil {\n"
                    "\t\treturn nil, vmerr.InternalError(err)\n"
                    "\t}",
                    "\t// fault: omit DeleteRewardDeposit so [0x80] remains claimable",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendRewards$",
            description="Omit DeleteRewardDeposit in CollectRewardMethod.ReceiveBlock allowing repeated double claims",
        ),
        NodeFault(
            name="stake-update-ignores-50-cap",
            suite="rewards",
            file_rel="internal/vm/contracts/stake/update.go",
            replacements=(
                (
                    "\tmaxEpochs := math.MaxInt32\n"
                    "\tif isDP {\n"
                    "\t\tmaxEpochs = resolved.Config().MaxRewardEpochsPerCall\n"
                    "\t}",
                    "\tmaxEpochs := math.MaxInt32\n"
                    "\tif false && isDP {\n"
                    "\t\tmaxEpochs = resolved.Config().MaxRewardEpochsPerCall\n"
                    "\t}",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendRewards$",
            description="Bypass post-DynamicPlasmaSpork MaxRewardEpochsPerCall (50) epoch cap in Stake.UpdateMethod.ReceiveBlock",
        ),
    ],
    "escrow": [
        NodeFault(
            name="htlc-unlock-allows-at-expiry",
            suite="escrow",
            file_rel="internal/vm/contracts/htlc/methods.go",
            replacements=(
                (
                    "\t// Step 3: strict now < ExpirationTime window.\n"
                    "\tnow := int64(frontier.TimestampUnix)\n"
                    "\tif now >= info.ExpirationTime {\n"
                    "\t\treturn nil, vmerr.ErrExpired\n"
                    "\t}",
                    "\t// Step 3: strict now < ExpirationTime window.\n"
                    "\tnow := int64(frontier.TimestampUnix)\n"
                    "\tif now > info.ExpirationTime {\n"
                    "\t\treturn nil, vmerr.ErrExpired\n"
                    "\t}",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendEscrow$",
            description="Relax strict now < ExpirationTime to now <= ExpirationTime in Htlc.UnlockMethod.ReceiveBlock",
        ),
        NodeFault(
            name="htlc-proxy-unlock-ignores-deny",
            suite="escrow",
            file_rel="internal/vm/contracts/htlc/methods.go",
            replacements=(
                (
                    "\tif !allowProxy && sendBlock.Address != info.HashLocked {\n"
                    "\t\treturn nil, vmerr.ErrPermissionDenied\n"
                    "\t}",
                    "\tif false && !allowProxy && sendBlock.Address != info.HashLocked {\n"
                    "\t\treturn nil, vmerr.ErrPermissionDenied\n"
                    "\t}",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendEscrow$",
            description="Ignore [0x02] allowProxy == false in Htlc.UnlockMethod.ReceiveBlock allowing denied proxy unlock",
        ),
        NodeFault(
            name="ptlc-reclaim-ignores-reclaim-lock",
            suite="escrow",
            file_rel="internal/vm/contracts/ptlc/methods.go",
            replacements=(
                (
                    "\tif _, hasReclaim, err := GetPtlcReclaimLock(ctx, id); err != nil {\n"
                    "\t\treturn nil, err\n"
                    "\t} else if hasReclaim {\n"
                    "\t\treturn nil, vmerr.ErrReclaimSignatureRequired\n"
                    "\t}",
                    "\tif _, hasReclaim, err := GetPtlcReclaimLock(ctx, id); err != nil {\n"
                    "\t\treturn nil, err\n"
                    "\t} else if false && hasReclaim {\n"
                    "\t\treturn nil, vmerr.ErrReclaimSignatureRequired\n"
                    "\t}",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendEscrow$",
            description="Omit ErrReclaimSignatureRequired check in Ptlc.ReclaimMethod.ReceiveBlock when [0x02] reclaim lock exists",
        ),
        NodeFault(
            name="ptlc-allows-secp256k1-reclaim-lock",
            suite="escrow",
            file_rel="internal/vm/contracts/ptlc/methods.go",
            replacements=(
                (
                    "\t// Secp256k1Point is FORBIDDEN as a reclaim lock (allowSecp256k1 = false -> ErrInvalidPointType).\n"
                    "\tif err := ValidatePointLock(param.ReclaimPointType, param.ReclaimPointLock, false); err != nil {\n"
                    "\t\treturn nil, err\n"
                    "\t}",
                    "\t// Secp256k1Point is FORBIDDEN as a reclaim lock (allowSecp256k1 = false -> ErrInvalidPointType).\n"
                    "\tif err := ValidatePointLock(param.ReclaimPointType, param.ReclaimPointLock, true); err != nil {\n"
                    "\t\treturn nil, err\n"
                    "\t}",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendEscrow$",
            description="Allow forbidden PointTypeSecp256k1Point as reclaim lock in Ptlc.CreateWithReclaimLockMethod",
        ),
        NodeFault(
            name="stake-post-dp-cancel-allows-double-revoke",
            suite="escrow",
            file_rel="internal/vm/contracts/stake/methods.go",
            replacements=(
                (
                    "\tif ctx.IsSporkActive(abi_common.DynamicPlasmaSporkID(ctx, m.params)) && info.RevokeTime != 0 {\n"
                    "\t\treturn nil, vmerr.ErrStakeAlreadyRevoked\n"
                    "\t}",
                    "\tif false && ctx.IsSporkActive(abi_common.DynamicPlasmaSporkID(ctx, m.params)) && info.RevokeTime != 0 {\n"
                    "\t\treturn nil, vmerr.ErrStakeAlreadyRevoked\n"
                    "\t}",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendEscrow$",
            description="Bypass post-DynamicPlasmaSpork ErrStakeAlreadyRevoked guard in Stake.CancelMethod.ReceiveBlock",
        ),
        NodeFault(
            name="plasma-cancel-fuse-skips-expiry",
            suite="escrow",
            file_rel="internal/vm/contracts/plasma/methods.go",
            replacements=(
                (
                    "\tif frontier.Height < info.ExpirationHeight {\n"
                    "\t\treturn nil, vmerr.ErrRevokeNotDue\n"
                    "\t}",
                    "\tif false && frontier.Height < info.ExpirationHeight {\n"
                    "\t\treturn nil, vmerr.ErrRevokeNotDue\n"
                    "\t}",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendEscrow$",
            description="Bypass frontier.Height < info.ExpirationHeight (ErrRevokeNotDue) guard in Plasma.CancelFuseMethod.ReceiveBlock",
        ),
    ],
    "bridge_swap": [
        NodeFault(
            name="swap-decay-wrong-epoch-offset",
            suite="bridge_swap",
            file_rel="internal/vm/contracts/swap/storage.go",
            replacements=(
                (
                    "\tnumTicks := delta / tick\n"
                    "\tif delta%tick == tick-1 {\n"
                    "\t\tnumTicks++\n"
                    "\t}",
                    "\tnumTicks := delta / tick\n"
                    "\tif false && delta%tick == tick-1 {\n"
                    "\t\tnumTicks++\n"
                    "\t}",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendBridgeSwap$",
            description="Drop +1 offset in Swap.DecayPercentage so (epoch - 90) / 30 shifts 119/389 decay boundaries by 1 epoch",
        ),
        NodeFault(
            name="bridge-redeem-skips-delay-check",
            suite="bridge_swap",
            file_rel="internal/vm/contracts/bridge/methods.go",
            replacements=(
                (
                    "\tif frontier.Height-req.RegistrationMomentumHeight < uint64(pair.RedeemDelay) {\n"
                    "\t\treturn nil, vmerr.ErrInvalidRedeemPeriod\n"
                    "\t}",
                    "\tif false && frontier.Height-req.RegistrationMomentumHeight < uint64(pair.RedeemDelay) {\n"
                    "\t\treturn nil, vmerr.ErrInvalidRedeemPeriod\n"
                    "\t}",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendBridgeSwap$",
            description="Bypass ErrInvalidRedeemPeriod delay check in Bridge.RedeemMethod.ReceiveBlock allowing early redemption",
        ),
        NodeFault(
            name="bridge-time-challenge-allows-equal-height",
            suite="bridge_swap",
            file_rel="internal/vm/abi_common/methods.go",
            replacements=(
                (
                    "\t\tif frontier.Height <= info.ChallengeStartHeight || frontier.Height-info.ChallengeStartHeight <= delay {\n"
                    "\t\t\treturn false, vmerr.ErrTimeChallengeNotDue\n"
                    "\t\t}",
                    "\t\tif frontier.Height <= info.ChallengeStartHeight || frontier.Height-info.ChallengeStartHeight < delay {\n"
                    "\t\t\treturn false, vmerr.ErrTimeChallengeNotDue\n"
                    "\t\t}",
                ),
                (
                    "\t} else if info.ChallengeStartHeight+delay >= frontier.Height {\n"
                    "\t\treturn false, vmerr.ErrTimeChallengeNotDue\n"
                    "\t}",
                    "\t} else if info.ChallengeStartHeight+delay > frontier.Height {\n"
                    "\t\treturn false, vmerr.ErrTimeChallengeNotDue\n"
                    "\t}",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendBridgeSwap$",
            description="Relax strict < to <= in abi_common.TimeChallenge so ChallengeStartHeight + delay == frontierHeight wrongly executes",
        ),
        NodeFault(
            name="liquidity-post-dp-skips-10000-bps-check",
            suite="bridge_swap",
            file_rel="internal/vm/contracts/liquidity/methods.go",
            replacements=(
                (
                    "\tif ctx.IsSporkActive(abi_common.DynamicPlasmaSporkID(ctx, params)) && len(tuples) > 0 {",
                    "\tif false && ctx.IsSporkActive(abi_common.DynamicPlasmaSporkID(ctx, params)) && len(tuples) > 0 {",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendBridgeSwap$",
            description="Bypass post-DynamicPlasmaSpork uint64 <= 10_000 / exact sum == 10_000 guard in Liquidity.SetTokenTupleMethod.ReceiveBlock",
        ),
        NodeFault(
            name="liquidity-legacy-update-skips-11th-quirk",
            suite="bridge_swap",
            file_rel="internal/vm/contracts/liquidity/update.go",
            replacements=(
                (
                    "\tfor {\n"
                    "\t\tif err := abi_common.CheckAndPerformUpdateEpochRecord(ctx, lastEpoch); err != nil {\n"
                    "\t\t\tif errors.Is(err, vmerr.ErrEpochUpdateTooRecent) {\n"
                    "\t\t\t\tbreak\n"
                    "\t\t\t}\n"
                    "\t\t\treturn nil, err\n"
                    "\t\t}\n"
                    "\t\t// CONSENSUS QUIRK (spec/07 §6): check len(result) >= 20 AFTER\n"
                    "\t\t// CheckAndPerformUpdateEpochRecord already incremented & persisted [0x83],\n"
                    "\t\t// permanently skipping the 11th due epoch!\n"
                    "\t\tif len(result) >= 20 {\n"
                    "\t\t\tbreak\n"
                    "\t\t}",
                    "\tfor {\n"
                    "\t\tif len(result) >= 20 {\n"
                    "\t\t\tbreak\n"
                    "\t\t}\n"
                    "\t\tif err := abi_common.CheckAndPerformUpdateEpochRecord(ctx, lastEpoch); err != nil {\n"
                    "\t\t\tif errors.Is(err, vmerr.ErrEpochUpdateTooRecent) {\n"
                    "\t\t\t\tbreak\n"
                    "\t\t\t}\n"
                    "\t\t\treturn nil, err\n"
                    "\t\t}",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendBridgeSwap$",
            description="Check len(result) >= 20 before CheckAndPerformUpdateEpochRecord in Liquidity.LegacyUpdateMethod breaking historical 11th-epoch skip",
        ),
    ],
    "sync_reorg": [
        NodeFault(
            name="reorg-allows-equal-height",
            suite="sync_reorg",
            file_rel="internal/protocol/reorg.go",
            replacements=(
                (
                    "\t// Enforce strict longest-chain rule: batchTail.Height MUST be strictly > ourHeight!\n"
                    "\tbatchTail := sideChain[len(sideChain)-1].Momentum\n"
                    "\tif batchTail.Height <= ourHeight {",
                    "\t// Enforce strict longest-chain rule: batchTail.Height MUST be strictly > ourHeight!\n"
                    "\tbatchTail := sideChain[len(sideChain)-1].Momentum\n"
                    "\tif batchTail.Height < ourHeight {",
                ),
                (
                    "\t\tif rm.mp.Height() <= ourHeight {\n"
                    "\t\t\tif importErr == nil {",
                    "\t\tif rm.mp.Height() < ourHeight {\n"
                    "\t\t\tif importErr == nil {",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendSyncReorg$",
            description="Relax strict > frontierHeight to >= in ReorgManager.ApplyBatch so equal-height side chains trigger reorg",
        ),
        NodeFault(
            name="reorg-allows-depth-above-30",
            suite="sync_reorg",
            file_rel="internal/protocol/reorg.go",
            replacements=(
                (
                    "\t\trollbackDepth := ourHeight - forkHH.Height\n"
                    "\t\teffectiveMax := rm.EffectiveMaxReorgDepth(ourHeight, finalizedHeight)\n"
                    "\t\tif rollbackDepth > effectiveMax {",
                    "\t\trollbackDepth := ourHeight - forkHH.Height\n"
                    "\t\teffectiveMax := rm.EffectiveMaxReorgDepth(ourHeight, finalizedHeight)\n"
                    "\t\tif false && rollbackDepth > effectiveMax {",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendSyncReorg$",
            description="Bypass rollbackDepth > effectiveMax (30-block / FinalityWatermark cap) guard in ReorgManager.ApplyBatch",
        ),
        NodeFault(
            name="budget-drops-8x-miss-penalty",
            suite="sync_reorg",
            file_rel="internal/protocol/budget.go",
            replacements=(
                (
                    "\t// LookupMissPenalty is the total lookup cost of a single GetBlocks miss (8x = 1 + 7).\n"
                    "\tLookupMissPenalty uint64 = 8",
                    "\t// LookupMissPenalty is the total lookup cost of a single GetBlocks miss (8x = 1 + 7).\n"
                    "\tLookupMissPenalty uint64 = 1",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendSyncReorg$",
            description="Drop 8x miss penalty (LookupMissPenalty 8 -> 1, LookupMissExtraCost 7 -> 0) in RequestBudget.ChargeGetBlocks",
        ),
        NodeFault(
            name="peerdb-evicts-established-before-newcomer",
            suite="sync_reorg",
            file_rel="internal/p2p/libp2p/peerdb.go",
            replacements=(
                (
                    "\tif hasNewcomer {\n"
                    "\t\treturn youngestID, true\n"
                    "\t}",
                    "\tif false && hasNewcomer {\n"
                    "\t\treturn youngestID, true\n"
                    "\t}",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendSyncReorg$",
            description="Bypass Tier-1 newcomer-before-established eviction preference in PeerDB.selectEvictionVictimLocked",
        ),
    ],
    "selector_rpc": [
        NodeFault(
            name="selector-tiebreak-prefers-smaller-hash",
            suite="selector_rpc",
            file_rel="internal/pillar/selector.go",
            replacements=(
                (
                    "\t// Tie-breaker #1: strictly LARGER 32-byte Hash wins in ContentSelector!\n"
                    "\tif hashCmp := bytes.Compare(a.Hash[:], b.Hash[:]); hashCmp != 0 {\n"
                    "\t\treturn hashCmp\n"
                    "\t}",
                    "\t// Tie-breaker #1: strictly LARGER 32-byte Hash wins in ContentSelector!\n"
                    "\tif hashCmp := bytes.Compare(a.Hash[:], b.Hash[:]); hashCmp != 0 {\n"
                    "\t\treturn -hashCmp\n"
                    "\t}",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendSelectorRPC$",
            description="Invert larger-hash (>) tie-breaker to smaller-hash (<) in pillar.CompareUserPriority",
        ),
        NodeFault(
            name="rpc-batch-skips-32003-cap",
            suite="selector_rpc",
            file_rel="internal/rpc/batch.go",
            replacements=(
                (
                    "\t\tif usedBytes+comma+len(respBytes) > d.maxRespBytes {\n"
                    "\t\t\ttruncated = true\n"
                    "\t\t\trespBytes = MarshalErrorResponse(resp.ID, ErrCodeResponseTooLarge, \"response too large\")\n"
                    "\t\t}",
                    "\t\tif false && usedBytes+comma+len(respBytes) > d.maxRespBytes {\n"
                    "\t\t\ttruncated = true\n"
                    "\t\t\trespBytes = MarshalErrorResponse(resp.ID, ErrCodeResponseTooLarge, \"response too large\")\n"
                    "\t\t}",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendSelectorRPC$",
            description="Bypass MaxBatchResponseBytes (25,000,000 B) -32003 tail truncation guard in rpc.Dispatcher.executeBatchRaw",
        ),
        NodeFault(
            name="rpc-concurrency-gate-allows-above-256",
            suite="selector_rpc",
            file_rel="internal/rpc/batch.go",
            replacements=(
                (
                    "\t\tif cur >= g.limit {\n"
                    "\t\t\treturn false\n"
                    "\t\t}",
                    "\t\tif false && cur >= g.limit {\n"
                    "\t\t\treturn false\n"
                    "\t\t}",
                ),
            ),
            go_pkg="./test/bend/...",
            test_regex="^TestBendSelectorRPC$",
            description="Bypass cur >= g.limit check in rpc.ConcurrencyGate.TryAcquire admitting requests above 256 cap",
        ),
    ],
}


@dataclasses.dataclass
class ParsedOutput:
    diffs: List[Tuple[str, str, str]]  # (scenario, node_line, model_line)
    checks: List[Tuple[str, int, str]]  # (scenario, step_idx, details)
    unreadables: List[Tuple[str, str]]  # (scenario, reason)
    build_failed: bool


def parse_go_test_output(output: str) -> ParsedOutput:
    diffs: List[Tuple[str, str, str]] = []
    checks: List[Tuple[str, int, str]] = []
    unreadables: List[Tuple[str, str]] = []
    build_failed = bool(BUILD_FAIL_RE.search(output))

    lines = output.splitlines()
    i = 0
    while i < len(lines):
        line = lines[i]

        um = UNREADABLE_RE.search(line)
        if um:
            unreadables.append((um.group(1).strip(), um.group(2).strip()))
            i += 1
            continue

        cm = CHECK_RE.search(line)
        if cm:
            checks.append((cm.group(1).strip(), int(cm.group(2)), cm.group(3).strip()))
            i += 1
            continue

        dm = DIFF_RE.search(line)
        if dm:
            scenario = dm.group(1).strip()
            node_line = ""
            model_line = ""
            # Scan the next few lines for `node:` and `model:` entries
            for j in range(i + 1, min(i + 6, len(lines))):
                nm = NODE_LINE_RE.search(lines[j])
                if nm and not node_line:
                    node_line = nm.group(1).strip()
                mm = MODEL_LINE_RE.search(lines[j])
                if mm and not model_line:
                    model_line = mm.group(1).strip()
                if node_line and model_line:
                    break
            diffs.append((scenario, node_line, model_line))
            i += 1
            continue

        i += 1

    return ParsedOutput(
        diffs=diffs,
        checks=checks,
        unreadables=unreadables,
        build_failed=build_failed,
    )


def has_unreadable_marker(parsed: ParsedOutput) -> Optional[str]:
    if parsed.unreadables:
        scen, reason = parsed.unreadables[0]
        return f"bend-unreadable in {scen}: {reason}"
    for scen, node_ln, model_ln in parsed.diffs:
        if node_ln == "?" or model_ln == "?" or node_ln.startswith("? ") or model_ln.startswith("? "):
            return f"unreadable `?` trace line in bend-diff ({scen})"
    return None


def apply_fault_to_text(fault: NodeFault, text: str) -> Tuple[Optional[str], Optional[str]]:
    mutated = text
    for old, new in fault.replacements:
        cnt = mutated.count(old)
        if cnt != 1:
            return (
                None,
                f"expected exactly 1 occurrence of target snippet in {fault.file_rel}, found {cnt}",
            )
        mutated = mutated.replace(old, new, 1)
    if mutated == text:
        return None, f"fault {fault.name} produced identical file text"
    return mutated, None


def run_fault(
    root: str,
    fault: NodeFault,
    dry_run: bool = False,
    keep_scratch: bool = False,
    go_pkg_override: Optional[str] = None,
) -> Tuple[str, str, int]:
    """Execute one `-overlay` fault injection and return (status, message, rc)."""
    orig_abs = os.path.abspath(os.path.join(root, fault.file_rel))
    if not os.path.isfile(orig_abs):
        return "ERROR", f"target Go file not found: {fault.file_rel}", 2

    with open(orig_abs, "r", encoding="utf-8") as fh:
        orig_text = fh.read()

    mutated_text, err = apply_fault_to_text(fault, orig_text)
    if err is not None or mutated_text is None:
        return "ERROR", err or "unknown mutation error", 2

    if dry_run:
        return "ok", f"overlay target verified cleanly ({fault.file_rel})", 0

    scratch_parent = os.path.abspath(os.path.join(root, "test", "bend", ".scratch"))
    os.makedirs(scratch_parent, exist_ok=True)
    work_dir = tempfile.mkdtemp(prefix=f"fault-{fault.suite}-{fault.name}-", dir=scratch_parent)
    try:
        mutated_abs = os.path.join(work_dir, os.path.basename(orig_abs))
        with open(mutated_abs, "w", encoding="utf-8") as fh:
            fh.write(mutated_text)

        overlay_abs = os.path.join(work_dir, "overlay.json")
        with open(overlay_abs, "w", encoding="utf-8") as fh:
            json.dump({"Replace": {orig_abs: mutated_abs}}, fh, indent=2)

        pkg = go_pkg_override or fault.go_pkg
        cmd = [
            "go",
            "test",
            "-tags",
            "bendrules",
            "-overlay",
            overlay_abs,
            "-count=1",
            "-v",
        ]
        if fault.test_regex:
            cmd.extend(["-run", fault.test_regex])
        cmd.append(pkg)

        env = os.environ.copy()
        env["BEND_RANDOM"] = "0"
        proc = subprocess.run(cmd, cwd=root, env=env, capture_output=True, text=True)
        combined = (proc.stdout or "") + "\n" + (proc.stderr or "")
        parsed = parse_go_test_output(combined)

        if parsed.build_failed:
            tail = " | ".join(ln.strip() for ln in combined.splitlines()[-6:] if ln.strip())
            return "ERROR", f"go test build failed under overlay: {tail}", 2

        unreadable = has_unreadable_marker(parsed)
        if unreadable is not None:
            return "ERROR", unreadable, 2

        if proc.returncode == 0:
            return "MISSED", "go test -tags bendrules PASSED despite injected Go fault", 1

        if not parsed.diffs and not parsed.checks:
            tail = " | ".join(ln.strip() for ln in combined.splitlines()[-6:] if ln.strip())
            return (
                "ERROR",
                f"go test failed (rc={proc.returncode}) without bend-diff: or bend-check: ({tail})",
                2,
            )

        for scen, node_ln, model_ln in parsed.diffs:
            if not node_ln or not model_ln:
                return (
                    "ERROR",
                    f"incomplete bend-diff for {scen} (node={node_ln!r}, model={model_ln!r})",
                    2,
                )

        if fault.expected_scenario_substr:
            matched_scen = any(
                fault.expected_scenario_substr in s for s, _, _ in parsed.diffs
            ) or any(
                fault.expected_scenario_substr in s for s, _, _ in parsed.checks
            )
            if not matched_scen:
                return (
                    "ERROR",
                    f"failed on unexpected scenario (expected substring {fault.expected_scenario_substr!r})",
                    2,
                )

        if parsed.diffs:
            scen, node_ln, model_ln = parsed.diffs[0]
            return (
                "caught",
                f"bend-diff({scen}): node={node_ln!r} vs model={model_ln!r}",
                0,
            )
        scen, step_idx, details = parsed.checks[0]
        return "caught", f"bend-check({scen} step {step_idx}): {details}", 0
    finally:
        if not keep_scratch:
            shutil.rmtree(work_dir, ignore_errors=True)
            try:
                if os.path.isdir(scratch_parent) and not os.listdir(scratch_parent):
                    os.rmdir(scratch_parent)
            except OSError:
                pass


def main(argv: Optional[List[str]] = None) -> int:
    parser = argparse.ArgumentParser(
        description="Run Go `-overlay` fault injection against `//go:build bendrules` tests."
    )
    parser.add_argument("--list", metavar="SUITE", help="List registered Go faults for SUITE")
    parser.add_argument("--suite", action="append", help="Suite(s) to run (repeatable)")
    parser.add_argument("--all", action="store_true", help="Run faults for all registered suites")
    parser.add_argument("--fault", default=None, help="Run only one named fault within --suite")
    parser.add_argument("--root", default=".", help="Repository root (default: .)")
    parser.add_argument("--pkg", default=None, help="Override Go package pattern")
    parser.add_argument(
        "--dry-run",
        action="store_true",
        help="Validate target Go files and exact single-occurrence snippets without running go test",
    )
    parser.add_argument(
        "--keep-scratch",
        action="store_true",
        help="Keep test/bend/.scratch/ overlay files after execution (debug)",
    )
    args = parser.parse_args(argv)

    if args.list:
        if args.list not in NODE_FAULTS:
            print(f"node_faults.py: unknown suite '{args.list}'", file=sys.stderr)
            return 2
        for f in NODE_FAULTS[args.list]:
            print(f.name)
        return 0

    suites: List[str] = []
    if args.all:
        suites = sorted(NODE_FAULTS.keys())
    elif args.suite:
        suites = args.suite
    elif args.dry_run:
        suites = sorted(NODE_FAULTS.keys())
    else:
        parser.print_help()
        return 2

    faults: List[NodeFault] = []
    for s in suites:
        if s not in NODE_FAULTS:
            print(f"node_faults.py: unknown suite '{s}'", file=sys.stderr)
            return 2
        for f in NODE_FAULTS[s]:
            if args.fault is None or f.name == args.fault:
                faults.append(f)

    if not faults:
        print("node_faults.py: no matching faults selected", file=sys.stderr)
        return 2

    caught = 0
    missed = 0
    errors = 0
    for f in faults:
        status, msg, rc = run_fault(
            root=args.root,
            fault=f,
            dry_run=args.dry_run,
            keep_scratch=args.keep_scratch,
            go_pkg_override=args.pkg,
        )
        tag = f"[{status}]".ljust(8)
        stream = sys.stdout if rc == 0 else sys.stderr
        print(f"  {tag} {f.suite}/{f.name}: {msg}", file=stream)
        if rc == 0:
            caught += 1
        elif rc == 1:
            missed += 1
        else:
            errors += 1

    total = len(faults)
    label = "verified" if args.dry_run else "caught"
    print(f"node_faults: {caught}/{total} {label} (missed={missed}, errors={errors})")
    return 0 if (missed == 0 and errors == 0) else 1


if __name__ == "__main__":
    sys.exit(main())
