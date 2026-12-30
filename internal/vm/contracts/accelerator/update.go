package accelerator

import (
	"errors"
	"slices"

	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// -----------------------------------------------------------------------------
// 7. Update (0x20093ea6)
// -----------------------------------------------------------------------------

type UpdateMethod struct {
	params *common.ProtocolParams
}

func (*UpdateMethod) Name() string      { return "Update" }
func (*UpdateMethod) Selector() [4]byte { return SelectorUpdate }
func (*UpdateMethod) ABI() *abi.Method {
	m := ABI().Methods["Update"]
	return &m
}

func (*UpdateMethod) validateSend(block *nom.AccountBlock, repack bool) error {
	if block == nil {
		return vmerr.ErrInvalidArguments
	}
	if err := ABI().UnpackEmptyMethod("Update", block.Data); err != nil {
		return vmerr.ErrUnpackError
	}
	if !block.Amount.IsZero() {
		return vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		block.Data = abi_common.PackUpdate()
	}
	return nil
}

func (m *UpdateMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	return m.validateSend(block, true)
}

func (m *UpdateMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	if err := m.validateSend(sendBlock, false); err != nil {
		return nil, err
	}
	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}
	running, err := IsAcceleratorRunning(ctx, params)
	if err != nil {
		return nil, err
	}
	if !running {
		return nil, vmerr.ErrAcceleratorEnded
	}
	if err := abi_common.CheckAndPerformUpdate(ctx, 0); err != nil {
		return nil, err
	}

	frontier := ctx.FrontierMomentum()
	frontierTs := int64(frontier.TimestampUnix)
	cfg := abi_common.ResolveParams(params).Config()
	isDP := ctx.IsSporkActive(types.Hash(cfg.DynamicPlasmaSporkID))

	projects, err := ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	activeList, err := listActivePillars(ctx)
	if err != nil {
		return nil, err
	}
	activePillars := newActivePillarSet(activeList)

	type sortableProject struct {
		proj         *Project
		currentPhase *Phase
		sortTs       int64
	}
	items := make([]sortableProject, 0, len(projects))
	for _, proj := range projects {
		var curPhase *Phase
		sortTs := frontierTs
		if len(proj.PhaseIds) > 0 {
			ph, err := GetPhase(ctx, proj.PhaseIds[len(proj.PhaseIds)-1])
			if err != nil {
				return nil, err
			}
			curPhase = ph
			sortTs = ph.CreationTimestamp
		}
		items = append(items, sortableProject{
			proj:         proj,
			currentPhase: curPhase,
			sortTs:       sortTs,
		})
	}

	// Stable-sort projects by currentPhase.CreationTimestamp ascending (frontierTs if phaseless; spec/07 §1.2).
	slices.SortStableFunc(items, func(a, b sortableProject) int {
		if a.sortTs < b.sortTs {
			return -1
		}
		if a.sortTs > b.sortTs {
			return 1
		}
		return 0
	})

	znnBal, err := ctx.Balance(types.ZnnTokenStandard)
	if err != nil {
		return nil, err
	}
	qsrBal, err := ctx.Balance(types.QsrTokenStandard)
	if err != nil {
		return nil, err
	}

	var blocks []*nom.AccountBlock
	maxBlocks := cfg.AcceleratorMaxBlocksPerUpdate

	for _, item := range items {
		proj := item.proj
		switch proj.Status {
		case StatusVoting:
			if proj.CreationTimestamp+cfg.AcceleratorProjectVotingPeriodSec >= frontierTs {
				passed, err := checkAcceleratorVotes(ctx, proj.Id, activePillars, isDP, cfg.AcceleratorQuorumPct)
				if err != nil {
					return nil, err
				}
				if passed {
					proj.Status = StatusActive
					proj.LastUpdateTimestamp = frontierTs
					if err := SaveProject(ctx, proj); err != nil {
						return nil, err
					}
				}
			} else {
				// Project voting period expired (< frontierTs).
				if isDP {
					// Post-DP: run final quorum tally before deciding Active (1) vs Closed (3).
					passed, err := checkAcceleratorVotes(ctx, proj.Id, activePillars, isDP, cfg.AcceleratorQuorumPct)
					if err != nil {
						return nil, err
					}
					if passed {
						proj.Status = StatusActive
						proj.LastUpdateTimestamp = frontierTs
					} else {
						proj.Status = StatusClosed
					}
				} else {
					// Pre-DP: unconditionally close expired voting project.
					proj.Status = StatusClosed
				}
				if err := SaveProject(ctx, proj); err != nil {
					return nil, err
				}
			}

		case StatusActive:
			curPhase := item.currentPhase
			if curPhase == nil || curPhase.Status != StatusVoting {
				continue
			}
			passed, err := checkAcceleratorVotes(ctx, curPhase.Id, activePillars, isDP, cfg.AcceleratorQuorumPct)
			if err != nil {
				return nil, err
			}
			if !passed {
				continue
			}
			if len(blocks) >= maxBlocks {
				continue
			}
			remZnn, remQsr, err := checkPhaseFunds(ctx, proj, curPhase)
			if err != nil {
				if errors.Is(err, vmerr.ErrAcceleratorInvalidFunds) {
					continue
				}
				return nil, err
			}
			if znnBal.Cmp(curPhase.ZnnFundsNeeded) < 0 || qsrBal.Cmp(curPhase.QsrFundsNeeded) < 0 {
				continue
			}

			// Emit 2 ContractSends (ZNN then QSR, even if 0!) with Data = phase.Id[32] (spec/07 §1.2).
			znnBal, _ = znnBal.Sub(curPhase.ZnnFundsNeeded)
			qsrBal, _ = qsrBal.Sub(curPhase.QsrFundsNeeded)
			blocks = append(blocks,
				ctx.EmitContractSend(proj.Owner, types.ZnnTokenStandard, curPhase.ZnnFundsNeeded, curPhase.Id[:]),
				ctx.EmitContractSend(proj.Owner, types.QsrTokenStandard, curPhase.QsrFundsNeeded, curPhase.Id[:]),
			)

			curPhase.Status = StatusPaid
			curPhase.AcceptedTimestamp = frontierTs
			if err := SavePhase(ctx, curPhase); err != nil {
				return nil, err
			}

			proj.LastUpdateTimestamp = frontierTs
			afterZnn, _ := remZnn.Sub(curPhase.ZnnFundsNeeded)
			afterQsr, _ := remQsr.Sub(curPhase.QsrFundsNeeded)
			if afterZnn.IsZero() && afterQsr.IsZero() {
				proj.Status = StatusCompleted
			}
			if err := SaveProject(ctx, proj); err != nil {
				return nil, err
			}
		}
	}

	return blocks, nil
}
