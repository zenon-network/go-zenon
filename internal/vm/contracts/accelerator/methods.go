package accelerator

import (
	"github.com/zenon-network/go-zenon-v1/internal/codec/abi"
	"github.com/zenon-network/go-zenon-v1/internal/common"
	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/types"
	"github.com/zenon-network/go-zenon-v1/internal/vm/abi_common"
	"github.com/zenon-network/go-zenon-v1/internal/vm/vmerr"
)

// -----------------------------------------------------------------------------
// AcceleratorContract & All 7 Methods (spec/05 §1.2, spec/07 §1)
// -----------------------------------------------------------------------------

// Contract is an immutable spork-variant instance of AcceleratorContract.
type Contract struct {
	methods map[[4]byte]abi_common.EmbeddedMethod
}

// NewContract constructs an immutable AcceleratorContract instance for a spork
// variant (spec/05 §1.2):
//   - acceleratorActive == false (Origin): exposes ONLY Donate().
//   - acceleratorActive == true (AcceleratorSpork): exposes all 7 methods.
func NewContract(params *common.ProtocolParams, acceleratorActive bool) *Contract {
	p := abi_common.ResolveParams(params)
	list := []abi_common.EmbeddedMethod{
		&DonateMethod{},
	}
	if acceleratorActive {
		list = append(list,
			&UpdateMethod{params: p},
			&CreateProjectMethod{params: p},
			&AddPhaseMethod{params: p},
			&UpdatePhaseMethod{params: p},
			&VoteByNameMethod{params: p},
			&VoteByProdAddressMethod{params: p},
		)
	}
	methods := make(map[[4]byte]abi_common.EmbeddedMethod, len(list))
	for _, m := range list {
		methods[m.Selector()] = m
	}
	return &Contract{methods: methods}
}

func (*Contract) Address() types.Address {
	return types.AcceleratorContract
}

func (c *Contract) GetMethod(selector [4]byte) (abi_common.EmbeddedMethod, bool) {
	m, ok := c.methods[selector]
	return m, ok
}

// -----------------------------------------------------------------------------
// 1. Donate (0xcb7f8b2a)
// -----------------------------------------------------------------------------

type DonateMethod struct{}

func (*DonateMethod) Name() string      { return "Donate" }
func (*DonateMethod) Selector() [4]byte { return SelectorDonate }
func (*DonateMethod) ABI() *abi.Method {
	m := ABI().Methods["Donate"]
	return &m
}

func (*DonateMethod) validateSend(block *nom.AccountBlock, repack bool) error {
	if block == nil {
		return vmerr.ErrInvalidArguments
	}
	if err := ABI().UnpackEmptyMethod("Donate", block.Data); err != nil {
		return vmerr.ErrUnpackError
	}
	if block.Amount.IsZero() {
		return vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		block.Data = abi_common.PackDonate()
	}
	return nil
}

func (m *DonateMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	return m.validateSend(block, true)
}

func (m *DonateMethod) ReceiveBlock(_ abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	if err := m.validateSend(sendBlock, false); err != nil {
		return nil, err
	}
	return nil, nil
}

// -----------------------------------------------------------------------------
// 2. CreateProject (0x77c044b6)
// -----------------------------------------------------------------------------

type CreateProjectMethod struct {
	params *common.ProtocolParams
}

func (*CreateProjectMethod) Name() string      { return "CreateProject" }
func (*CreateProjectMethod) Selector() [4]byte { return SelectorCreateProject }
func (*CreateProjectMethod) ABI() *abi.Method {
	m := ABI().Methods["CreateProject"]
	return &m
}

func (m *CreateProjectMethod) validateSend(block *nom.AccountBlock, params *common.ProtocolParams, repack bool) (*CreateProjectParam, error) {
	if block == nil {
		return nil, vmerr.ErrInvalidArguments
	}
	param := &CreateProjectParam{}
	if err := ABI().UnpackMethod(param, "CreateProject", block.Data); err != nil {
		return nil, vmerr.ErrUnpackError
	}
	if err := CheckMetaDataStatic(param.Name, param.Description, param.Url, param.ZnnFundsNeeded, param.QsrFundsNeeded, params); err != nil {
		return nil, err
	}
	fee := abi_common.ResolveParams(params).Config().AcceleratorProjectCreationFeeZnn
	if block.TokenStandard != types.ZnnTokenStandard || block.Amount != fee {
		return nil, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod(
			"CreateProject",
			param.Name,
			param.Description,
			param.Url,
			param.ZnnFundsNeeded,
			param.QsrFundsNeeded,
		)
		if err != nil {
			return nil, err
		}
		block.Data = packed
	}
	return param, nil
}

func (m *CreateProjectMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, m.params, true)
	return err
}

func (m *CreateProjectMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}
	param, err := m.validateSend(sendBlock, params, false)
	if err != nil {
		return nil, err
	}
	running, err := IsAcceleratorRunning(ctx, params)
	if err != nil {
		return nil, err
	}
	if !running {
		return nil, vmerr.ErrAcceleratorEnded
	}
	frontier := ctx.FrontierMomentum()
	now := int64(frontier.TimestampUnix)

	proj := &Project{
		Id:                  sendBlock.Hash,
		Owner:               sendBlock.Address,
		Name:                param.Name,
		Description:         param.Description,
		Url:                 param.Url,
		ZnnFundsNeeded:      param.ZnnFundsNeeded,
		QsrFundsNeeded:      param.QsrFundsNeeded,
		CreationTimestamp:   now,
		LastUpdateTimestamp: now,
		Status:              StatusVoting,
		PhaseIds:            []types.Hash{},
	}
	if err := SaveProject(ctx, proj); err != nil {
		return nil, err
	}
	if err := abi_common.SaveVotableHash(ctx, proj.Id); err != nil {
		return nil, err
	}
	return nil, nil
}

// -----------------------------------------------------------------------------
// 3. AddPhase (0xc7e13ddc)
// -----------------------------------------------------------------------------

type AddPhaseMethod struct {
	params *common.ProtocolParams
}

func (*AddPhaseMethod) Name() string      { return "AddPhase" }
func (*AddPhaseMethod) Selector() [4]byte { return SelectorAddPhase }
func (*AddPhaseMethod) ABI() *abi.Method {
	m := ABI().Methods["AddPhase"]
	return &m
}

// validateSend intentionally performs NO token/amount check (spec/07 §1.2).
func (m *AddPhaseMethod) validateSend(block *nom.AccountBlock, params *common.ProtocolParams, repack bool) (*PhaseParam, error) {
	if block == nil {
		return nil, vmerr.ErrInvalidArguments
	}
	param := &PhaseParam{}
	if err := ABI().UnpackMethod(param, "AddPhase", block.Data); err != nil {
		return nil, vmerr.ErrUnpackError
	}
	if err := CheckMetaDataStatic(param.Name, param.Description, param.Url, param.ZnnFundsNeeded, param.QsrFundsNeeded, params); err != nil {
		return nil, err
	}
	if repack {
		packed, err := ABI().PackMethod(
			"AddPhase",
			param.Id,
			param.Name,
			param.Description,
			param.Url,
			param.ZnnFundsNeeded,
			param.QsrFundsNeeded,
		)
		if err != nil {
			return nil, err
		}
		block.Data = packed
	}
	return param, nil
}

func (m *AddPhaseMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, m.params, true)
	return err
}

func (m *AddPhaseMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}
	param, err := m.validateSend(sendBlock, params, false)
	if err != nil {
		return nil, err
	}
	running, err := IsAcceleratorRunning(ctx, params)
	if err != nil {
		return nil, err
	}
	if !running {
		return nil, vmerr.ErrAcceleratorEnded
	}

	proj, err := GetProject(ctx, param.Id)
	if err != nil {
		return nil, err
	}
	if proj.Owner != sendBlock.Address || proj.Status != StatusActive {
		return nil, vmerr.ErrPermissionDenied
	}
	if len(proj.PhaseIds) > 0 {
		lastPhase, err := GetPhase(ctx, proj.PhaseIds[len(proj.PhaseIds)-1])
		if err != nil {
			return nil, err
		}
		if lastPhase.Status != StatusPaid {
			return nil, vmerr.ErrPermissionDenied
		}
	}

	now := int64(ctx.FrontierMomentum().TimestampUnix)
	ph := &Phase{
		Id:                sendBlock.Hash,
		ProjectId:         proj.Id,
		Name:              param.Name,
		Description:       param.Description,
		Url:               param.Url,
		ZnnFundsNeeded:    param.ZnnFundsNeeded,
		QsrFundsNeeded:    param.QsrFundsNeeded,
		CreationTimestamp: now,
		AcceptedTimestamp: 0,
		Status:            StatusVoting,
	}
	if _, _, err := checkPhaseFunds(ctx, proj, ph); err != nil {
		return nil, err
	}

	proj.PhaseIds = append(proj.PhaseIds, ph.Id)
	proj.LastUpdateTimestamp = now
	if err := SavePhase(ctx, ph); err != nil {
		return nil, err
	}
	if err := SaveProject(ctx, proj); err != nil {
		return nil, err
	}
	if err := abi_common.SaveVotableHash(ctx, ph.Id); err != nil {
		return nil, err
	}
	return nil, nil
}

// -----------------------------------------------------------------------------
// 4. UpdatePhase (0xc1d7d323)
// -----------------------------------------------------------------------------

type UpdatePhaseMethod struct {
	params *common.ProtocolParams
}

func (*UpdatePhaseMethod) Name() string      { return "UpdatePhase" }
func (*UpdatePhaseMethod) Selector() [4]byte { return SelectorUpdatePhase }
func (*UpdatePhaseMethod) ABI() *abi.Method {
	m := ABI().Methods["UpdatePhase"]
	return &m
}

// validateSend intentionally performs NO token/amount check (spec/07 §1.2).
func (m *UpdatePhaseMethod) validateSend(block *nom.AccountBlock, params *common.ProtocolParams, repack bool) (*PhaseParam, error) {
	if block == nil {
		return nil, vmerr.ErrInvalidArguments
	}
	param := &PhaseParam{}
	if err := ABI().UnpackMethod(param, "UpdatePhase", block.Data); err != nil {
		return nil, vmerr.ErrUnpackError
	}
	if err := CheckMetaDataStatic(param.Name, param.Description, param.Url, param.ZnnFundsNeeded, param.QsrFundsNeeded, params); err != nil {
		return nil, err
	}
	if repack {
		packed, err := ABI().PackMethod(
			"UpdatePhase",
			param.Id,
			param.Name,
			param.Description,
			param.Url,
			param.ZnnFundsNeeded,
			param.QsrFundsNeeded,
		)
		if err != nil {
			return nil, err
		}
		block.Data = packed
	}
	return param, nil
}

func (m *UpdatePhaseMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, m.params, true)
	return err
}

func (m *UpdatePhaseMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}
	param, err := m.validateSend(sendBlock, params, false)
	if err != nil {
		return nil, err
	}
	running, err := IsAcceleratorRunning(ctx, params)
	if err != nil {
		return nil, err
	}
	if !running {
		return nil, vmerr.ErrAcceleratorEnded
	}

	proj, err := GetProject(ctx, param.Id)
	if err != nil {
		return nil, err
	}
	if proj.Owner != sendBlock.Address {
		return nil, vmerr.ErrPermissionDenied
	}
	if len(proj.PhaseIds) == 0 {
		return nil, vmerr.ErrDataNonExistent
	}

	lastIdx := len(proj.PhaseIds) - 1
	oldPhase, err := GetPhase(ctx, proj.PhaseIds[lastIdx])
	if err != nil {
		return nil, err
	}
	if oldPhase.Status != StatusVoting {
		return nil, vmerr.ErrPermissionDenied
	}

	now := int64(ctx.FrontierMomentum().TimestampUnix)
	newPhase := &Phase{
		Id:                sendBlock.Hash,
		ProjectId:         proj.Id,
		Name:              param.Name,
		Description:       param.Description,
		Url:               param.Url,
		ZnnFundsNeeded:    param.ZnnFundsNeeded,
		QsrFundsNeeded:    param.QsrFundsNeeded,
		CreationTimestamp: now,
		AcceptedTimestamp: 0,
		Status:            StatusVoting,
	}
	if _, _, err := checkPhaseFunds(ctx, proj, newPhase); err != nil {
		return nil, err
	}

	// Delete oldPhase's [0x85] votes, [0x86] votableHash, and [0x0d] record.
	if err := deletePillarVotes(ctx, oldPhase.Id); err != nil {
		return nil, err
	}
	if err := abi_common.DeleteVotableHash(ctx, oldPhase.Id); err != nil {
		return nil, err
	}
	if err := DeletePhase(ctx, oldPhase.Id); err != nil {
		return nil, err
	}

	// Replace PhaseIds[last] leaving proj.LastUpdateTimestamp UNCHANGED (spec/07 §1.2)!
	proj.PhaseIds[lastIdx] = newPhase.Id
	if err := SavePhase(ctx, newPhase); err != nil {
		return nil, err
	}
	if err := SaveProject(ctx, proj); err != nil {
		return nil, err
	}
	if err := abi_common.SaveVotableHash(ctx, newPhase.Id); err != nil {
		return nil, err
	}
	return nil, nil
}

// -----------------------------------------------------------------------------
// 5. VoteByName (0x5c6c1064)
// -----------------------------------------------------------------------------

type VoteByNameMethod struct {
	params *common.ProtocolParams
}

func (*VoteByNameMethod) Name() string      { return "VoteByName" }
func (*VoteByNameMethod) Selector() [4]byte { return SelectorVoteByName }
func (*VoteByNameMethod) ABI() *abi.Method {
	m := ABI().Methods["VoteByName"]
	return &m
}

func (*VoteByNameMethod) validateSend(block *nom.AccountBlock, repack bool) (*VoteByNameParam, error) {
	if block == nil {
		return nil, vmerr.ErrInvalidArguments
	}
	param := &VoteByNameParam{}
	if err := ABI().UnpackMethod(param, "VoteByName", block.Data); err != nil {
		return nil, vmerr.ErrUnpackError
	}
	if param.Vote >= VoteMax {
		return nil, vmerr.ErrForbiddenParam
	}
	if !block.Amount.IsZero() {
		return nil, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod("VoteByName", param.Id, param.PillarName, param.Vote)
		if err != nil {
			return nil, err
		}
		block.Data = packed
	}
	return param, nil
}

func (m *VoteByNameMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *VoteByNameMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	param, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}
	if _, err := abi_common.GetVotableHash(ctx, param.Id); err != nil {
		return nil, err
	}
	if err := checkPostDPProjectExpiry(ctx, param.Id, params); err != nil {
		return nil, err
	}
	pInfo, err := findActivePillarByName(ctx, param.PillarName, sendBlock.Address)
	if err != nil {
		return nil, err
	}
	if err := abi_common.SavePillarVote(ctx, &abi_common.PillarVote{
		Id:   param.Id,
		Name: pInfo.Name,
		Vote: param.Vote,
	}); err != nil {
		return nil, err
	}
	return nil, nil
}

// -----------------------------------------------------------------------------
// 6. VoteByProdAddress (0x90ed001c)
// -----------------------------------------------------------------------------

type VoteByProdAddressMethod struct {
	params *common.ProtocolParams
}

func (*VoteByProdAddressMethod) Name() string      { return "VoteByProdAddress" }
func (*VoteByProdAddressMethod) Selector() [4]byte { return SelectorVoteByProdAddress }
func (*VoteByProdAddressMethod) ABI() *abi.Method {
	m := ABI().Methods["VoteByProdAddress"]
	return &m
}

func (*VoteByProdAddressMethod) validateSend(block *nom.AccountBlock, repack bool) (*VoteByProdAddressParam, error) {
	if block == nil {
		return nil, vmerr.ErrInvalidArguments
	}
	param := &VoteByProdAddressParam{}
	if err := ABI().UnpackMethod(param, "VoteByProdAddress", block.Data); err != nil {
		return nil, vmerr.ErrUnpackError
	}
	if param.Vote >= VoteMax {
		return nil, vmerr.ErrForbiddenParam
	}
	if !block.Amount.IsZero() {
		return nil, vmerr.ErrInvalidTokenOrAmount
	}
	if repack {
		packed, err := ABI().PackMethod("VoteByProdAddress", param.Id, param.Vote)
		if err != nil {
			return nil, err
		}
		block.Data = packed
	}
	return param, nil
}

func (m *VoteByProdAddressMethod) ValidateSendBlock(block *nom.AccountBlock) error {
	_, err := m.validateSend(block, true)
	return err
}

func (m *VoteByProdAddressMethod) ReceiveBlock(ctx abi_common.VmContext, sendBlock *nom.AccountBlock) ([]*nom.AccountBlock, error) {
	param, err := m.validateSend(sendBlock, false)
	if err != nil {
		return nil, err
	}
	params := m.params
	if ctx.Params() != nil {
		params = ctx.Params()
	}
	if _, err := abi_common.GetVotableHash(ctx, param.Id); err != nil {
		return nil, err
	}
	if err := checkPostDPProjectExpiry(ctx, param.Id, params); err != nil {
		return nil, err
	}
	pInfo, err := findActivePillarByProdAddr(ctx, sendBlock.Address)
	if err != nil {
		return nil, err
	}
	if err := abi_common.SavePillarVote(ctx, &abi_common.PillarVote{
		Id:   param.Id,
		Name: pInfo.Name,
		Vote: param.Vote,
	}); err != nil {
		return nil, err
	}
	return nil, nil
}
