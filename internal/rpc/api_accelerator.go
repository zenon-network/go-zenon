package rpc

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/contracts/accelerator"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// -----------------------------------------------------------------------------
// 11. embedded.accelerator (5 Methods — "projectID" casing, -32000 on missing!)
// -----------------------------------------------------------------------------

type rpcVoteBreakdown struct {
	ID    string `json:"id"`
	Total uint32 `json:"total"`
	Yes   uint32 `json:"yes"`
	No    uint32 `json:"no"`
}

// rpcPhase enforces spec/08 §3.1–§3.2 exact casing override: "projectID" (capital ID!).
type rpcPhase struct {
	ID                string     `json:"id"`
	ProjectID         string     `json:"projectID"`
	Name              string     `json:"name"`
	Description       string     `json:"description"`
	URL               string     `json:"url"`
	ZnnFundsNeeded    AmountJSON `json:"znnFundsNeeded"`
	QsrFundsNeeded    AmountJSON `json:"qsrFundsNeeded"`
	CreationTimestamp int64      `json:"creationTimestamp"`
	AcceptedTimestamp int64      `json:"acceptedTimestamp"`
	Status            uint8      `json:"status"`
}

type rpcPhaseWithVotes struct {
	Phase rpcPhase         `json:"phase"`
	Votes rpcVoteBreakdown `json:"votes"`
}

type rpcProject struct {
	ID                  string              `json:"id"`
	Owner               string              `json:"owner"`
	Name                string              `json:"name"`
	Description         string              `json:"description"`
	URL                 string              `json:"url"`
	ZnnFundsNeeded      AmountJSON          `json:"znnFundsNeeded"`
	QsrFundsNeeded      AmountJSON          `json:"qsrFundsNeeded"`
	CreationTimestamp   int64               `json:"creationTimestamp"`
	LastUpdateTimestamp int64               `json:"lastUpdateTimestamp"`
	Status              uint8               `json:"status"`
	PhaseIDs            []string            `json:"phaseIds"`
	Votes               rpcVoteBreakdown    `json:"votes"`
	Phases              []rpcPhaseWithVotes `json:"phases"`
}

type rpcProjectList struct {
	Count int          `json:"count"`
	List  []rpcProject `json:"list"`
}

type rpcPillarVote struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Vote uint8  `json:"vote"`
}

func toRPCPhase(ph *accelerator.Phase) rpcPhase {
	return rpcPhase{
		ID:                ph.Id.String(),
		ProjectID:         ph.ProjectId.String(),
		Name:              ph.Name,
		Description:       ph.Description,
		URL:               ph.Url,
		ZnnFundsNeeded:    AmountJSON(ph.ZnnFundsNeeded),
		QsrFundsNeeded:    AmountJSON(ph.QsrFundsNeeded),
		CreationTimestamp: ph.CreationTimestamp,
		AcceptedTimestamp: ph.AcceptedTimestamp,
		Status:            ph.Status,
	}
}

func computeVoteBreakdown(vctx abi_common.VmContext, id types.Hash) (rpcVoteBreakdown, error) {
	prefix := abi_common.PillarVotePrefix(id)
	it, err := vctx.NewStorageIter(prefix[:])
	if err != nil {
		return rpcVoteBreakdown{}, err
	}
	defer it.Close()

	vb := rpcVoteBreakdown{ID: id.String()}
	for it.First(); it.Valid(); it.Next() {
		var pv abi_common.PillarVote
		if err := abi_common.CommonABI().UnpackVariable(&pv, "pillarVote", it.Value()); err != nil {
			continue
		}
		vb.Total++
		switch pv.Vote {
		case accelerator.VoteYes:
			vb.Yes++
		case accelerator.VoteNo:
			vb.No++
		}
	}
	if err := it.Error(); err != nil {
		return rpcVoteBreakdown{}, err
	}
	return vb, nil
}

func toRPCProject(vctx abi_common.VmContext, p *accelerator.Project) (rpcProject, error) {
	vb, err := computeVoteBreakdown(vctx, p.Id)
	if err != nil {
		return rpcProject{}, err
	}
	phaseIDs := make([]string, len(p.PhaseIds))
	phases := make([]rpcPhaseWithVotes, 0, len(p.PhaseIds))
	for i, pid := range p.PhaseIds {
		phaseIDs[i] = pid.String()
		if ph, pErr := accelerator.GetPhase(vctx, pid); pErr == nil && ph != nil {
			pvb, vbErr := computeVoteBreakdown(vctx, pid)
			if vbErr != nil {
				return rpcProject{}, vbErr
			}
			phases = append(phases, rpcPhaseWithVotes{
				Phase: toRPCPhase(ph),
				Votes: pvb,
			})
		}
	}
	return rpcProject{
		ID:                  p.Id.String(),
		Owner:               p.Owner.String(),
		Name:                p.Name,
		Description:         p.Description,
		URL:                 p.Url,
		ZnnFundsNeeded:      AmountJSON(p.ZnnFundsNeeded),
		QsrFundsNeeded:      AmountJSON(p.QsrFundsNeeded),
		CreationTimestamp:   p.CreationTimestamp,
		LastUpdateTimestamp: p.LastUpdateTimestamp,
		Status:              p.Status,
		PhaseIDs:            phaseIDs,
		Votes:               vb,
		Phases:              phases,
	}, nil
}

type acceleratorAPI struct {
	b *Backend
}

func registerEmbeddedAcceleratorAPI(d *Dispatcher, b *Backend) {
	d.RegisterModule("embedded.accelerator")
	api := &acceleratorAPI{b: b}
	d.RegisterMethod("embedded.accelerator.getAll", api.getAll)
	d.RegisterMethod("embedded.accelerator.getProjectById", api.getProjectById)
	d.RegisterMethod("embedded.accelerator.getPhaseById", api.getPhaseById)
	d.RegisterMethod("embedded.accelerator.getVoteBreakdown", api.getVoteBreakdown)
	d.RegisterMethod("embedded.accelerator.getPillarVotes", api.getPillarVotes)
}

func (api *acceleratorAPI) getAll(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 2, 2)
	if err != nil {
		return nil, err
	}
	pIdx, pSize, err := decodePageParams(params, 0, MaxPageSize)
	if err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()
	vctx, err := api.b.contractVmContext(ms, types.AcceleratorContract)
	if err != nil {
		return nil, err
	}
	projects, err := accelerator.ListProjects(vctx)
	if err != nil {
		return nil, err
	}
	all := make([]rpcProject, 0, len(projects))
	for _, p := range projects {
		rp, err := toRPCProject(vctx, p)
		if err != nil {
			return nil, err
		}
		all = append(all, rp)
	}
	slices.SortFunc(all, func(a, b rpcProject) int {
		if a.LastUpdateTimestamp != b.LastUpdateTimestamp {
			if a.LastUpdateTimestamp > b.LastUpdateTimestamp {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	page, _ := paginateSlice(all, pIdx, pSize)
	return rpcProjectList{Count: len(all), List: page}, nil
}

func (api *acceleratorAPI) getProjectById(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 1, 1)
	if err != nil {
		return nil, err
	}
	id, err := decodeHashArg(params, 0)
	if err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()
	vctx, err := api.b.contractVmContext(ms, types.AcceleratorContract)
	if err != nil {
		return nil, err
	}
	proj, err := accelerator.GetProject(vctx, id)
	if err != nil {
		return nil, toRPCError(err)
	}
	if proj == nil {
		return nil, &RPCError{Code: ErrCodeDefault, Message: "project not found"}
	}
	return toRPCProject(vctx, proj)
}

func (api *acceleratorAPI) getPhaseById(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 1, 1)
	if err != nil {
		return nil, err
	}
	id, err := decodeHashArg(params, 0)
	if err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()
	vctx, err := api.b.contractVmContext(ms, types.AcceleratorContract)
	if err != nil {
		return nil, err
	}
	ph, err := accelerator.GetPhase(vctx, id)
	if err != nil {
		return nil, toRPCError(err)
	}
	if ph == nil {
		return nil, &RPCError{Code: ErrCodeDefault, Message: "phase not found"}
	}
	vb, err := computeVoteBreakdown(vctx, id)
	if err != nil {
		return nil, err
	}
	return rpcPhaseWithVotes{
		Phase: toRPCPhase(ph),
		Votes: vb,
	}, nil
}

func (api *acceleratorAPI) getVoteBreakdown(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 1, 1)
	if err != nil {
		return nil, err
	}
	id, err := decodeHashArg(params, 0)
	if err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()
	vctx, err := api.b.contractVmContext(ms, types.AcceleratorContract)
	if err != nil {
		return nil, err
	}
	return computeVoteBreakdown(vctx, id)
}

func (api *acceleratorAPI) getPillarVotes(_ context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams(raw, 2, 2)
	if err != nil {
		return nil, err
	}
	name, err := decodeArg[string](params, 0)
	if err != nil {
		return nil, err
	}
	if len(name) > MaxPillarNameLen {
		return nil, &RPCError{Code: ErrCodeDefault, Message: "pillar name exceeds 40 bytes"}
	}
	// Bounded walk: never materialises more than MaxPillarVoteHashes
	// entries (LUP-203, #66).
	hashes, err := decodeHashListArg(params, 1, MaxPillarVoteHashes)
	if err != nil {
		return nil, err
	}
	ms, rel, err := requireMomentumStore(api.b)
	if err != nil {
		return nil, err
	}
	defer rel()
	vctx, err := api.b.contractVmContext(ms, types.AcceleratorContract)
	if err != nil {
		return nil, err
	}
	out := make([]*rpcPillarVote, len(hashes))
	for i, id := range hashes {
		pv, err := abi_common.GetPillarVote(vctx, id, name)
		if errors.Is(err, vmerr.ErrDataNonExistent) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if pv != nil {
			out[i] = &rpcPillarVote{
				ID:   pv.Id.String(),
				Name: pv.Name,
				Vote: pv.Vote,
			}
		}
	}
	return out, nil
}
