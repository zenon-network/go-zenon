//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	eabi "github.com/ethereum/go-ethereum/accounts/abi"
	ecommon "github.com/ethereum/go-ethereum/common"
	gethcrypto "github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/crypto/secp256k1"

	"github.com/zenon-network/go-zenon/chain/nom"
	zcrypto "github.com/zenon-network/go-zenon/common/crypto"
	"github.com/zenon-network/go-zenon/common/types"
	"github.com/zenon-network/go-zenon/rpc/api"
	"github.com/zenon-network/go-zenon/vm/constants"
	"github.com/zenon-network/go-zenon/vm/embedded/definition"
	"github.com/zenon-network/go-zenon/vm/embedded/implementation"
	"github.com/zenon-network/go-zenon/wallet"
)

// The TestFast groups need the test build with fast constants
// (docs/TESTING.md, procedure P11): a 10-minute epoch, locks of minutes and
// a bridge administrator whose key the driver holds. They cover what cannot
// be reached on a stock binary in a test run: expiry of locks, rewards and
// administration. The rules are the node's own; only the durations and one
// address differ.

// frontierTime is the timestamp of the frontier momentum.
func frontierTime(t *testing.T) int64 {
	t.Helper()
	m, err := net.Frontier()
	if err != nil {
		t.Fatal(err)
	}
	return int64(m.TimestampUnix)
}

// rewardBook is what a reward contract shows for one address at one moment:
// how many epochs it has processed, the uncollected amount, and the amount
// credited per epoch. The count is read before and after the other two and
// the reading is repeated until it did not change in between. The count is
// held against the chain's clock: it cannot be more than the finished
// epochs, nor lag them by more than one.
type rewardBook struct {
	processed int64
	credit    *big.Int
	other     *big.Int // the deposit's amount of the other token
	perEpoch  map[int64]*big.Int
	perOther  map[int64]*big.Int // the history of the other token
	tip       uint64             // height of the reward contract's newest block when the book was read; set by quietBook
}

var digits = regexp.MustCompile(`^[0-9]+$`)

// sum is what the book credits for epochs from..to-1.
func (b rewardBook) sum(from, to int64) *big.Int {
	s := new(big.Int)
	for e := from; e < to; e++ {
		if v := b.perEpoch[e]; v != nil {
			s.Add(s, v)
		}
	}
	return s
}

func readRewardBook(t *testing.T, contract string, addr types.Address, field string) rewardBook {
	t.Helper()
	return readBook(t, contract, addr, field, -1)
}

// readBook reads the book. With exact >= 0, every count it sees, on each
// try, must be exact: a book read after a collect that sees the processed
// count move, even once and back, makes the run inconclusive.
func readBook(t *testing.T, contract string, addr types.Address, field string, exact int64) rewardBook {
	t.Helper()
	// Rows decode into their wire types (RewardHistoryEntryMarshal): an
	// epoch that is not a JSON integer, such as "0" or 1e-400, fails the
	// decode instead of rounding, and a missing field stays nil.
	type row struct {
		Epoch *int64  `json:"epoch"`
		Znn   *string `json:"znnAmount"`
		Qsr   *string `json:"qsrAmount"`
	}
	type page struct {
		Count *int64 `json:"count"`
		List  *[]row `json:"list"`
	}
	render := func(l []row) string {
		var b strings.Builder
		for _, r := range l {
			fmt.Fprintf(&b, "[%d %s %s]", *r.Epoch, *r.Znn, *r.Qsr)
		}
		return b.String()
	}
	for try := 0; try < 6; try++ {
		var first, second page
		var reward obj
		finishedLow := epochNow(t)
		get(t, &first, "embedded."+contract+".getFrontierRewardByPage", addr, 0, 50)
		get(t, &reward, "embedded."+contract+".getUncollectedReward", addr)
		get(t, &second, "embedded."+contract+".getFrontierRewardByPage", addr, 0, 50)
		finishedHigh := epochNow(t)
		if first.Count == nil || first.List == nil || second.Count == nil || second.List == nil {
			t.Fatalf("%s reward history of %s has no count or no list", contract, addr)
		}
		if exact >= 0 && (*first.Count != exact || *second.Count != exact) {
			t.Fatalf("%s: the processed epoch count read %d and %d after the collect, %d before; an epoch was processed around the collect (or the read went back), so this run is inconclusive", contract, *first.Count, *second.Count, exact)
		}
		if *first.Count != *second.Count {
			continue
		}
		// Both pages must have the wire form of the history: an integral
		// epoch number and amounts as strings of digits. Then they must say
		// the same, row for row: a value that changes between them is not a
		// reading of the book.
		for _, l := range []*[]row{first.List, second.List} {
			for _, e := range *l {
				if e.Epoch == nil || e.Znn == nil || e.Qsr == nil || !digits.MatchString(*e.Znn) || !digits.MatchString(*e.Qsr) {
					t.Fatalf("%s reward history of %s: an entry not in the history's form: %+v", contract, addr, e)
				}
			}
		}
		if a, b := render(*first.List), render(*second.List); a != b {
			if exact >= 0 {
				t.Fatalf("%s: the reward history read %s and then %s after the collect; the book changed while it was read, so this run is inconclusive", contract, a, b)
			}
			continue
		}
		// The history is dense, one entry per processed epoch, zero amounts
		// included (rpc/api/embedded/shared.go), so the first page of 50
		// holds every epoch while there are at most 50.
		if *second.Count > 50 {
			t.Fatalf("%s reward history of %s has %d epochs, more than one page of 50; this case reads one page", contract, addr, *second.Count)
		}
		if int64(len(*second.List)) != *second.Count {
			t.Fatalf("%s reward history of %s: %d entries for %d processed epochs", contract, addr, len(*second.List), *second.Count)
		}
		if *second.Count > finishedHigh || *second.Count < finishedLow-1 {
			t.Fatalf("the %s contract has processed %d epoch(s); %d to %d were finished when that was read", contract, *second.Count, finishedLow, finishedHigh)
		}
		otherField := map[string]string{"qsrAmount": "znnAmount", "znnAmount": "qsrAmount"}[field]
		if _, ok := reward[field]; !ok || reward[otherField] == nil || str(reward["address"]) != addr.String() {
			t.Fatalf("%s uncollected reward of %s: want address, %s and %s, got %v", contract, addr, field, otherField, reward)
		}
		book := rewardBook{processed: *second.Count, credit: bigOf(t, reward[field]), other: bigOf(t, reward[otherField]), perEpoch: map[int64]*big.Int{}, perOther: map[int64]*big.Int{}}
		for _, e := range *second.List {
			mine, theirs := *e.Qsr, *e.Znn
			if field == "znnAmount" {
				mine, theirs = *e.Znn, *e.Qsr
			}
			epoch := *e.Epoch
			v, ok := new(big.Int).SetString(mine, 10)
			if _, twice := book.perEpoch[epoch]; !ok || twice || v.Sign() < 0 || epoch < 0 || epoch >= book.processed {
				t.Fatalf("%s reward history of %s: bad entry %s with %d epochs processed", contract, addr, render([]row{e}), book.processed)
			}
			o, ok := new(big.Int).SetString(theirs, 10)
			if !ok || o.Sign() < 0 {
				t.Fatalf("%s reward history of %s: bad %s in entry %s", contract, addr, otherField, render([]row{e}))
			}
			book.perEpoch[epoch], book.perOther[epoch] = v, o
		}
		return book
	}
	t.Fatalf("%s reward history of %s changed during six readings in a row", contract, addr)
	return rewardBook{}
}

// quietBook waits until a collect can be judged exactly and returns the
// book read then: the contract has processed every finished epoch, and the
// running epoch has at least two minutes left, both from one frontier
// momentum read just after the book. A collect pays the stored deposit and
// processes no epoch itself (CollectRewardMethod in
// vm/embedded/implementation/common.go); epochs are processed by update
// calls to the contract once an epoch has ended. The book also records the
// height of the contract's newest block, read before and after it and the
// same, so the collect can later be placed on the contract's chain relative
// to every update.
func quietBook(t *testing.T, contract string, to, addr types.Address, field string) rewardBook {
	t.Helper()
	epoch := int64(constants.MomentumsPerEpoch) * 10
	var first struct {
		List []struct {
			Timestamp int64 `json:"timestamp"`
		} `json:"list"`
	}
	get(t, &first, "ledger.getMomentumsByHeight", 1, 1)
	if len(first.List) != 1 || first.List[0].Timestamp == 0 {
		t.Fatalf("genesis momentum: %+v", first)
	}
	var book rewardBook
	eventually(t, 2*time.Duration(epoch)*time.Second, "the "+contract+" contract has processed every finished epoch with two minutes of the running one left", func() bool {
		tipBefore := contractTip(t, to)
		book = readRewardBook(t, contract, addr, field)
		if contractTip(t, to) != tipBefore {
			return false
		}
		book.tip = tipBefore
		since := frontierTime(t) - first.List[0].Timestamp
		return book.processed == since/epoch && epoch-since%epoch >= 120
	})
	return book
}

// contractTip is the height of the contract's newest block.
func contractTip(t *testing.T, contract types.Address) uint64 {
	t.Helper()
	var tip *api.AccountBlock
	get(t, &tip, "ledger.getFrontierAccountBlock", contract)
	if tip == nil || tip.Address != contract || tip.Height == 0 {
		t.Fatalf("the newest block of %s reads as %+v", contract, tip)
	}
	return tip.Height
}

// collectExactly collects a reward for an account that has never collected
// one, from a book read by quietBook and already checked by the case, and
// requires the outcome to the unit.
//
// Before: the credit is positive and exactly what the history credits,
// since nothing was ever collected, and the deposit holds nothing of the
// other token. The collect's receive must make exactly one instruction to
// the token contract, a mint of that credit to the account; the token
// contract's receive of it must succeed and make exactly one send, that
// amount of that token to the account, and that send is the one the driver
// receives. The balance rises by exactly the credit.
//
// Afterwards the history of the epochs processed before is unchanged and
// the other token is still nil. If no epoch was processed meanwhile,
// nothing is uncollected. If some were, every update call the contract
// answered since the book was read must come after the collect on the
// contract's chain, and what is uncollected is exactly what those epochs
// credit.
func collectExactly(t *testing.T, kp *wallet.KeyPair, contract string, to types.Address, data []byte, zts types.ZenonTokenStandard, field string, before rewardBook,
	epochOK func(epoch int64, v *big.Int) string) (paid *big.Int) {
	t.Helper()
	for e := int64(0); e < before.processed; e++ {
		if before.perOther[e].Sign() != 0 {
			t.Fatalf("%s: epoch %d credits %s of the other token to an account that earns only %s", contract, e, before.perOther[e], zts)
		}
	}
	if before.credit.Sign() <= 0 || before.credit.Cmp(before.sum(0, before.processed)) != 0 || before.other.Sign() != 0 {
		t.Fatalf("%s: %s is uncollected and %s of the other token, but the history of an account that never collected credits %s over %d epoch(s)", contract, before.credit, before.other, before.sum(0, before.processed), before.processed)
	}
	balance := bal(t, kp.Address, zts)
	res := callOK(t, kp, to, data, znn, units(0))
	var mints []*nom.AccountBlock
	for _, d := range res.Receive.DescendantBlocks {
		if d.Address == to && nom.IsSendBlock(d.BlockType) {
			mints = append(mints, d)
		}
	}
	if len(mints) != 1 || len(res.Receive.DescendantBlocks) != 1 || mints[0].BlockType != nom.BlockTypeContractSend || mints[0].ToAddress != types.TokenContract || mints[0].Amount == nil || mints[0].Amount.Sign() != 0 {
		t.Fatalf("%s collect: want exactly one zero-amount instruction to the token contract, the receive made %+v", contract, res.Receive.DescendantBlocks)
	}
	mint := new(definition.MintParam)
	if err := definition.ABIToken.UnpackMethod(mint, definition.MintMethodName, mints[0].Data); err != nil {
		t.Fatalf("%s collect: the instruction to the token contract is not a mint: %v", contract, err)
	}
	if mint.TokenStandard != zts || mint.ReceiveAddress != kp.Address || mint.Amount == nil || mint.Amount.Cmp(before.credit) != 0 {
		t.Fatalf("%s collect: mint %s of %s to %s; want %s of %s to %s, the credit", contract, mint.Amount, mint.TokenStandard, mint.ReceiveAddress, before.credit, zts, kp.Address)
	}
	// The token contract's answer to the mint, the same on every endpoint.
	minted, err := net.WaitAnswer(mints[0], wait)
	if err != nil {
		t.Fatalf("%s collect: the token contract's receive of the mint: %v", contract, err)
	}
	if !minted.OK() || len(minted.Receive.DescendantBlocks) != 1 {
		t.Fatalf("%s collect: the token contract answered the mint with status %d and %d blocks: %+v", contract, minted.Status, len(minted.Receive.DescendantBlocks), minted.Receive.DescendantBlocks)
	}
	pay := minted.Receive.DescendantBlocks[0]
	if pay.Address != types.TokenContract || pay.ToAddress != kp.Address || pay.TokenStandard != zts || pay.Amount == nil || pay.Amount.Cmp(before.credit) != 0 || pay.BlockType != nom.BlockTypeContractSend {
		t.Fatalf("%s collect: the token contract sent %s of %s to %s; want %s of %s to %s", contract, pay.Amount, pay.TokenStandard, pay.ToAddress, before.credit, zts, kp.Address)
	}
	// The receipt of the mint, the same on every endpoint: succeeded, the
	// same payment field by field, and confirmed in one and the same momentum
	// (hash and height) that lists it. An endpoint that does not have the
	// receipt yet gets a while.
	confirmedIn := minted.Receive.ConfirmationDetail // as WaitAnswer read it on the first endpoint
	receiptOK := func(r *api.AccountBlock) bool {
		return r.BlockType == nom.BlockTypeContractReceive && r.Address == types.TokenContract && r.Hash == minted.Receive.Hash &&
			r.Height == minted.Receive.Height && r.MomentumAcknowledged == minted.Receive.MomentumAcknowledged && r.PreviousHash == minted.Receive.PreviousHash &&
			len(r.Data) == 8 && binary.BigEndian.Uint64(r.Data) == StatusSuccess && r.FromBlockHash == mints[0].Hash &&
			len(r.DescendantBlocks) == 1 && net.SameBlock(r.DescendantBlocks[0], pay)
	}
	for i := range net.URLs {
		var r *api.AccountBlock
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		for {
			var err error
			r, err = net.BlockCtx(ctx, i, minted.Receive.Hash)
			if err == nil && r != nil && !receiptOK(r) {
				cancel()
				t.Fatalf("%s: the token contract's receive %s of the mint reads differently: %+v", net.URLs[i], minted.Receive.Hash, r)
			}
			if err == nil && r != nil && r.ConfirmationDetail != nil {
				break
			}
			if err != nil || ctx.Err() != nil {
				cancel()
				t.Fatalf("%s: no confirmed receipt %s of the mint within a minute (error %v)", net.URLs[i], minted.Receive.Hash, err)
			}
			time.Sleep(time.Second)
		}
		cancel()
		if !receiptOK(r) {
			t.Fatalf("%s: the token contract's receive %s of the mint reads differently: %+v", net.URLs[i], minted.Receive.Hash, r)
		}
		if err := net.ConfirmedOn(i, r); err != nil {
			t.Fatalf("%s: %v", net.URLs[i], err)
		}
		if confirmedIn == nil || r.ConfirmationDetail.MomentumHash != confirmedIn.MomentumHash || r.ConfirmationDetail.MomentumHeight != confirmedIn.MomentumHeight {
			t.Fatalf("%s confirms the mint's receipt in momentum %s at height %d, %s in %s at height %d", net.URLs[0], confirmedIn.MomentumHash, confirmedIn.MomentumHeight,
				net.URLs[i], r.ConfirmationDetail.MomentumHash, r.ConfirmationDetail.MomentumHeight)
		}
	}
	receiveAll(t, kp, 1)
	if !net.ReceivedSend(pay.Hash) {
		t.Fatalf("%s collect: the account did not receive the token contract's send %s", contract, pay.Hash)
	}
	paid = new(big.Int).Sub(bal(t, kp.Address, zts), balance)
	after := readBook(t, contract, kp.Address, field, before.processed)
	if after.processed < before.processed {
		t.Fatalf("%s: %d epochs were processed before the collect and %d after", contract, before.processed, after.processed)
	}
	for e := int64(0); e < before.processed; e++ {
		if before.perEpoch[e].Cmp(after.perEpoch[e]) != 0 || before.perOther[e].Cmp(after.perOther[e]) != 0 {
			t.Errorf("%s: the reward history of epoch %d changed across the collect, from %v and %v to %v and %v", contract, e, before.perEpoch[e], before.perOther[e], after.perEpoch[e], after.perOther[e])
		}
	}
	for e := before.processed; e < after.processed; e++ {
		if why := epochOK(e, after.perEpoch[e]); why != "" {
			t.Errorf("%s: epoch %d, processed around the collect: %s", contract, e, why)
		}
		if after.perOther[e].Sign() != 0 {
			t.Errorf("%s: epoch %d, processed around the collect, credits %s of the other token", contract, e, after.perOther[e])
		}
	}
	if paid.Cmp(before.credit) != 0 || after.other.Sign() != 0 {
		t.Errorf("%s collect: the balance rose by %s and %s of the other token is uncollected; the credit was %s", contract, paid, after.other, before.credit)
	}
	// The collect was made with every finished epoch processed and two
	// minutes of the running one left (quietBook). If an epoch was processed
	// around it all the same, the public reads cannot tell which receive
	// processed it, before the collect or after: the outcome is not judged,
	// and the case fails as inconclusive. Run it again.
	if after.processed != before.processed {
		t.Fatalf("%s: %d epoch(s) were processed around the collect; which credit the collect paid cannot be told from the public reads, so this run is inconclusive", contract, after.processed-before.processed)
	}
	if after.credit.Sign() != 0 {
		t.Errorf("%s collect: %s left uncollected, and no epoch was processed around the collect", contract, after.credit)
	}
	return paid
}

// epochNow is the index of the running epoch, from the chain's own clock:
// the frontier momentum's time, the genesis momentum's time, and the epoch
// length the driver was built with. It is also the number of finished epochs.
func epochNow(t *testing.T) int64 {
	t.Helper()
	var first struct {
		List []struct {
			Height    uint64 `json:"height"`
			Timestamp int64  `json:"timestamp"`
		} `json:"list"`
	}
	get(t, &first, "ledger.getMomentumsByHeight", 1, 1)
	if len(first.List) != 1 || first.List[0].Height != 1 || first.List[0].Timestamp == 0 {
		t.Fatalf("genesis momentum: %+v", first)
	}
	return (frontierTime(t) - first.List[0].Timestamp) / (int64(constants.MomentumsPerEpoch) * 10)
}

func listOf(v obj) []interface{} {
	list, _ := v["list"].([]interface{})
	return list
}

func TestFastPlasma(t *testing.T) {
	fastGroup(t)
	a := newAccount(t, 110, 0, 100, 1000)
	plasma := types.PlasmaContract
	var id types.Hash

	t.Run("FP-1_cancel_after_expiry_returns_the_qsr", func(t *testing.T) {
		cover(t, "E1", "contract-method", "plasma.CancelFuse")
		cover(t, "E12", "contract-method", "plasma.CancelFuse")
		before := bal(t, a.Address, qsr)
		id = callOK(t, a, plasma, definition.ABIPlasma.PackMethodPanic(definition.FuseMethodName, a.Address), qsr, coins(50)).Send.Hash
		cancel := definition.ABIPlasma.PackMethodPanic(definition.CancelFuseMethodName, id)
		callFail(t, a, plasma, cancel, znn, units(0)) // still inside the lock
		eventually(t, 6*time.Minute, "the fusion becomes revocable", func() bool {
			var entries obj
			get(t, &entries, "embedded.plasma.getEntriesByAddress", a.Address, 0, 10)
			list := listOf(entries)
			return len(list) == 1 && str(list[0].(obj)["isRevocable"]) == "true"
		})
		callOK(t, a, plasma, cancel, znn, units(0))
		receiveAll(t, a, 1)
		wantBig(t, "QSR after the cancel", bal(t, a.Address, qsr), before)
		var entries obj
		get(t, &entries, "embedded.plasma.getEntriesByAddress", a.Address, 0, 10)
		if str(entries["count"]) != "0" {
			t.Errorf("fusion entries after the cancel: %v", entries)
		}
	})

	t.Run("FP-2_second_cancel_fails", func(t *testing.T) {
		cover(t, "E4", "contract-method", "plasma.CancelFuse")
		callFail(t, a, plasma, definition.ABIPlasma.PackMethodPanic(definition.CancelFuseMethodName, id), znn, units(0))
	})
}

func TestFastStake(t *testing.T) {
	fastGroup(t)
	a := newAccount(t, 112, 200, 0, 1500)
	idle := newAccount(t, 113, 0, 0, 500)
	stake := types.StakeContract
	collect := definition.ABIStake.PackMethodPanic(definition.CollectRewardMethodName)
	stakedIn := int64(-1) // the epoch in which the stakes were made
	// The two stakes as the contract holds them: start and revoke times are
	// the timestamps of the momentums their receives acknowledge (the
	// contract stamps its frontier momentum's time), weights from the
	// contract's own entries. From DynamicPlasmaSpork a second cancel is
	// refused and leaves the revoke time unchanged.
	var short, long stakeRecord

	t.Run("FS-1_cancel_after_expiry_returns_the_znn", func(t *testing.T) {
		cover(t, "E1", "contract-method", "stake.Cancel")
		cover(t, "E12", "contract-method", "stake.Cancel")
		before := bal(t, a.Address, znn)
		shortRes := callOK(t, a, stake, definition.ABIStake.PackMethodPanic(definition.StakeMethodName, constants.StakeTimeMinSec), znn, coins(10))
		id := shortRes.Send.Hash
		short.start = ackTime(t, shortRes)
		// A second, long stake keeps earning for FS-2.
		longRes := callOK(t, a, stake, definition.ABIStake.PackMethodPanic(definition.StakeMethodName, constants.StakeTimeMaxSec), znn, coins(100))
		long.start = ackTime(t, longRes)
		// The epoch the stakes count from is the one the contract executed
		// in: that of the momentum the long stake's receive acknowledges.
		stakedIn = (long.start - genesisTime(t)) / (int64(constants.MomentumsPerEpoch) * 10)
		// What each stake weighs, worked out from what was signed, not read
		// from the node: amount times (9 + duration in stake time units) / 10
		// (getWeightedStakeAmount).
		short.weight = weighted(coins(10), constants.StakeTimeMinSec)
		long.weight = weighted(coins(100), constants.StakeTimeMaxSec)
		var entries obj
		get(t, &entries, "embedded.stake.getEntriesByAddress", a.Address, 0, 10)
		var expiry int64
		// Each signed stake must be listed exactly once, and nothing else:
		// the weights checked below are those of entries actually returned.
		seen := map[string]int{}
		for _, e := range listOf(entries) {
			seen[str(e.(obj)["id"])]++
		}
		if len(listOf(entries)) != 2 || seen[id.String()] != 1 || seen[longRes.Send.Hash.String()] != 1 || str(entries["count"]) != "2" {
			t.Fatalf("stake entries: want the short stake %s and the long stake %s once each and nothing else, got %v", id, longRes.Send.Hash, entries)
		}
		for _, e := range listOf(entries) {
			switch str(e.(obj)["id"]) {
			case id.String():
				fmt.Sscan(str(e.(obj)["expirationTimestamp"]), &expiry)
				if w := bigOf(t, e.(obj)["weightedAmount"]); w.Cmp(short.weight) != 0 {
					t.Errorf("the short stake weighs %s; staked for its duration it must weigh %s", w, short.weight)
				}
			case longRes.Send.Hash.String():
				if w := bigOf(t, e.(obj)["weightedAmount"]); w.Cmp(long.weight) != 0 {
					t.Errorf("the long stake weighs %s; staked for its duration it must weigh %s", w, long.weight)
				}
			}
		}
		if short.weight == nil || long.weight == nil || short.weight.Sign() <= 0 || long.weight.Sign() <= 0 {
			t.Fatalf("stake entries without a positive weighted amount: %v", entries)
		}
		if expiry == 0 {
			t.Fatalf("stake entry not found: %v", entries)
		}
		cancel := definition.ABIStake.PackMethodPanic(definition.CancelStakeMethodName, id)
		// A cancelled entry stays, with amount zero, until the reward update
		// of the epoch it was cancelled in, which runs after that epoch
		// ends. Both cancels must therefore execute in one epoch: the first
		// is made with three minutes of it left, and an epoch that ends
		// between them makes the run inconclusive, not a failure.
		epochLen := int64(constants.MomentumsPerEpoch) * 10
		genesis := genesisTime(t)
		epochOf := func(at int64) int64 { return (at - genesis) / epochLen }
		eventually(t, 5*time.Minute+2*time.Duration(epochLen)*time.Second, "the stake expires with three minutes of the running epoch left", func() bool {
			at := frontierTime(t)
			return at >= expiry && epochLen-(at-genesis)%epochLen >= 180
		})
		short.revoke = ackTime(t, callOK(t, a, stake, cancel, znn, units(0)))
		firstIn := epochOf(short.revoke)
		receiveAll(t, a, 1)
		wantBig(t, "ZNN after the cancel", bal(t, a.Address, znn), new(big.Int).Sub(before, coins(100)))
		if now := epochOf(frontierTime(t)); now != firstIn {
			t.Fatalf("epoch %d ended before the second cancel (the first executed in it, now %d): its reward update may have removed the entry, so this run is inconclusive; run the group again", firstIn, now)
		}
		// Within the epoch, once DynamicPlasmaSpork is active, a second cancel
		// is refused with ErrStakeAlreadyRevoked, emits no descendant block,
		// and leaves short.revoke at the first cancel's timestamp.
		after := bal(t, a.Address, znn)
		// The epoch the second cancel executed in is read before its outcome
		// is judged: a refusal after the epoch ended could come after the
		// reward update removed the entry, making the run inconclusive.
		res, err := call(a, stake, cancel, znn, units(0))
		if err == nil && res != nil && res.Receive != nil {
			if in := epochOf(ackTime(t, res)); in != firstIn {
				t.Fatalf("the second cancel executed in epoch %d, the first in %d (status %d): this run is inconclusive; run the group again", in, firstIn, res.Status)
			}
		}
		mustFail(t, res, err)
		wantBig(t, "ZNN after a second cancel", bal(t, a.Address, znn), after)
		cover(t, "E4", "contract-method", "stake.Cancel")
	})

	t.Run("FS-2_collect_the_reward_of_a_finished_epoch", func(t *testing.T) {
		cover(t, "E1", "contract-method", "stake.CollectReward")
		if stakedIn < 0 {
			t.Fatalf("FS-1 did not record the epoch of the stake; run the group as a whole on a fresh chain")
		}
		// Wait for the contract to process the epoch the stakes were made in:
		// a credit from an earlier epoch (the short stake can open one epoch
		// before the long) is not yet the epoch this case judges.
		eventually(t, 25*time.Minute, "the stake contract processes the epoch the stakes were made in", func() bool {
			b := readRewardBook(t, "stake", a.Address, "qsrAmount")
			return b.processed > stakedIn && b.credit.Sign() > 0
		})
		// One reading of the books, checked here and then carried into the
		// collect: the count of processed epochs, held against the clock by
		// readRewardBook, the credit and the history per epoch.
		book := quietBook(t, "stake", stake, a.Address, "qsrAmount")
		amount := book.credit
		// Independent of the node's own accrual: this account holds the only
		// stakes on a fresh chain (P11).
		if stakedIn < 0 {
			t.Fatalf("FS-1 did not record the epoch of the stake; run the group as a whole on a fresh chain")
		}
		// What each processed epoch must credit, to the unit, worked out as
		// the contract does (computeStakeRewardsForEpoch, getWeightedStake):
		// each stake weighs its weighted amount times the seconds it was
		// active within the epoch, its share is the epoch's pool times its
		// weight over the total, rounded down, and this account, the only
		// staker on a fresh chain, gets the sum of its two shares.
		if short.start == 0 || long.start == 0 || short.revoke == 0 {
			t.Fatalf("FS-1 did not record both stakes and the cancel; run the group as a whole on a fresh chain")
		}
		genesis := genesisTime(t)
		length := int64(constants.MomentumsPerEpoch) * 10
		expected := func(e int64) *big.Int {
			from, to := genesis+e*length, genesis+(e+1)*length
			shares := []*big.Int{short.weightIn(from, to), long.weightIn(from, to)}
			total := new(big.Int).Add(shares[0], shares[1])
			sum := new(big.Int)
			if total.Sign() == 0 {
				return sum
			}
			pool := constants.StakeQsrRewardPerEpoch(uint64(e))
			for _, w := range shares {
				sum.Add(sum, new(big.Int).Quo(new(big.Int).Mul(pool, w), total))
			}
			return sum
		}
		epochOK := func(e int64, v *big.Int) string {
			if want := expected(e); v.Cmp(want) != 0 {
				return fmt.Sprintf("pays %s QSR; from the two stakes' weights and times the contract owes %s", v, want)
			}
			return ""
		}
		if book.processed <= stakedIn {
			t.Fatalf("the stake contract has processed %d epoch(s) and the stake was made in epoch %d", book.processed, stakedIn)
		}
		for e := int64(0); e < book.processed; e++ {
			v := book.perEpoch[e]
			if v == nil {
				v = new(big.Int)
			}
			if why := epochOK(e, v); why != "" {
				t.Errorf("reward history, epoch %d: %s", e, why)
			}
		}
		// The credit is exactly what the processed epochs owe.
		owed := new(big.Int)
		for e := int64(0); e < book.processed; e++ {
			owed.Add(owed, expected(e))
		}
		if amount.Cmp(owed) != 0 {
			t.Fatalf("stake reward %s; over the %d processed epoch(s) the two stakes are owed %s", amount, book.processed, owed)
		}
		paid := collectExactly(t, a, "stake", stake, collect, qsr, "qsrAmount", book, epochOK)
		t.Logf("collected %s QSR units", paid)
		t.Logf("stake reward: %s QSR units for %d settled epoch(s), pool %s per epoch", amount, book.processed-stakedIn, constants.StakeQsrRewardPerEpoch(0))
	})

	t.Run("FS-3_collect_with_nothing_to_collect_fails", func(t *testing.T) {
		cover(t, "E4", "contract-method", "stake.CollectReward")
		callFail(t, idle, stake, collect, znn, units(0))
	})
}

func TestFastPillar(t *testing.T) {
	fastGroup(t)
	delegator := newAccount(t, 114, 1000, 0, 1000)
	pillar := types.PillarContract
	pack := func(name string, args ...interface{}) []byte {
		return definition.ABIPillars.PackMethodPanic(name, args...)
	}
	collect := pack(definition.CollectRewardMethodName)

	// Delegate first: the reward of an epoch goes to those delegating in it.
	callOK(t, delegator, pillar, pack(definition.DelegateMethodName, "dev1"), znn, units(0))

	var cost string
	if err := net.Call(&cost, "embedded.pillar.getQsrRegistrationCost"); err != nil {
		t.Fatal(err)
	}
	costQsr, _ := new(big.Int).SetString(cost, 10)
	costCoins := new(big.Int).Div(costQsr, coins(1)).Int64()
	owner := fundFrom(t, net.Key(8), 115, 15010, costCoins+10)
	name := "e2e-fast-" + runTag
	producer := net.Key(runBase + 116).Address

	t.Run("FPI-1_register_with_the_qsr_deposit", func(t *testing.T) {
		cover(t, "E1", "contract-method", "pillars.Register", "pillars.DepositQsr")
		callOK(t, owner, pillar, pack(definition.DepositQsrMethodName), qsr, costQsr)
		before := bal(t, owner.Address, znn)
		callOK(t, owner, pillar, pack(definition.RegisterMethodName, name, producer, owner.Address, uint8(0), uint8(100)), znn, constants.PillarStakeAmount)
		wantBig(t, "ZNN staked", bal(t, owner.Address, znn), new(big.Int).Sub(before, constants.PillarStakeAmount))
		var info, all obj
		get(t, &info, "embedded.pillar.getByName", name)
		get(t, &all, "embedded.pillar.getAll", 0, 10)
		if str(info["ownerAddress"]) != owner.Address.String() || str(info["producerAddress"]) != producer.String() || str(all["count"]) != "4" {
			t.Errorf("pillar read back: %v, count %v", info, all["count"])
		}
		var deposited string
		get(t, &deposited, "embedded.pillar.getDepositedQsr", owner.Address)
		if deposited != "0" {
			t.Errorf("deposited QSR after registration: %s, want 0 (it is burned)", deposited)
		}
		var free bool
		get(t, &free, "embedded.pillar.checkNameAvailability", name)
		if free {
			t.Errorf("name of a registered pillar reported as available")
		}
	})

	t.Run("FPI-3_update_by_the_owner", func(t *testing.T) {
		cover(t, "E1", "contract-method", "pillars.UpdatePillar")
		callOK(t, owner, pillar, pack(definition.UpdatePillarMethodName, name, producer, owner.Address, uint8(10), uint8(90)), znn, units(0))
		var info obj
		get(t, &info, "embedded.pillar.getByName", name)
		if str(info["giveMomentumRewardPercentage"]) != "10" || str(info["giveDelegateRewardPercentage"]) != "90" ||
			str(info["producerAddress"]) != producer.String() || str(info["withdrawAddress"]) != owner.Address.String() {
			t.Errorf("pillar after the update: %v, want give percentages 10 and 90 and unchanged addresses", info)
		}
		// A stranger's update must change none of it.
		callFail(t, delegator, pillar, pack(definition.UpdatePillarMethodName, name, producer, delegator.Address, uint8(50), uint8(50)), znn, units(0))
		var after obj
		get(t, &after, "embedded.pillar.getByName", name)
		if str(after["giveMomentumRewardPercentage"]) != "10" || str(after["giveDelegateRewardPercentage"]) != "90" || str(after["withdrawAddress"]) != owner.Address.String() {
			t.Errorf("pillar after a stranger's update: %v", after)
		}
		cover(t, "E3", "contract-method", "pillars.UpdatePillar")
	})

	// FPI-7 and FPI-8 pin the electorate of an accelerator tally (#274):
	// with the dynamic plasma spork enforced, which the test build's genesis
	// does from height 0, only the votes of pillars active at the update
	// count, and the turnout is measured against those pillars. The pillar
	// of this group casts the only vote on a project of its own. One vote of
	// four active pillars is short of the turnout (100 <= 4 * 33). Once the
	// pillar is revoked, three are active; counted, its stored vote would
	// clear the turnout (100 > 3 * 33) and accept the project, which is
	// what a node that still counts every stored vote does.
	az := types.AcceleratorContract
	packAZ := func(name string, args ...interface{}) []byte {
		return definition.ABIAccelerator.PackMethodPanic(name, args...)
	}
	activePillars := func(t *testing.T) int {
		t.Helper()
		var all obj
		get(t, &all, "embedded.pillar.getAll", 0, 10)
		active := 0
		for _, p := range listOf(all) {
			if str(p.(obj)["revokeTimestamp"]) == "0" {
				active++
			}
		}
		return active
	}
	breakdownIsOneYes := func(t *testing.T, id types.Hash, when string) {
		t.Helper()
		var votes obj
		get(t, &votes, "embedded.accelerator.getVoteBreakdown", id)
		if str(votes["yes"]) != "1" || str(votes["no"]) != "0" || str(votes["total"]) != "1" {
			t.Fatalf("stored votes on the project %s: %v, want the one yes of %s", when, votes, name)
		}
	}
	var electorateProject types.Hash
	// revokedAt is the revoke's time as the contract stamps it: the
	// timestamp of the momentum its receive acknowledges. getByName does
	// not return a revoked pillar, so FPI-8 cannot read it there.
	var revokedAt int64

	t.Run("FPI-7_one_vote_of_four_active_pillars_does_not_accept_a_project", func(t *testing.T) {
		cover(t, "E1", "contract-method", "accelerator.VoteByName")
		var info obj
		get(t, &info, "embedded.pillar.getByName", name)
		if str(info["revokeTimestamp"]) != "0" {
			t.Fatalf("the pillar %s is revoked before its vote: %v", name, info)
		}
		if n := activePillars(t); n != 4 {
			t.Fatalf("active pillars before the vote: %d, want 4", n)
		}
		project := callOK(t, delegator, az, packAZ(definition.CreateProjectMethodName, "e2e electorate "+runTag, "voted on by one pillar", "e2e.test", coins(10), coins(100)), znn, constants.ProjectCreationAmount).Send.Hash
		callOK(t, owner, az, packAZ(definition.VoteByNameMethodName, project, name, definition.VoteYes), znn, units(0))
		breakdownIsOneYes(t, project, "after the vote")
		at := updateExecutedAbove(t, delegator, frontierHeight(t))
		var got obj
		get(t, &got, "embedded.accelerator.getProjectById", project)
		if str(got["status"]) != fmt.Sprint(definition.VotingStatus) {
			t.Fatalf("project after the update at momentum %d, with one vote of four active pillars: status %v, want %d (voting)", at, got["status"], definition.VotingStatus)
		}
		electorateProject = project
	})

	t.Run("FPI-4_revoke_inside_the_lock_fails_then_succeeds_in_the_window", func(t *testing.T) {
		cover(t, "E1", "contract-method", "pillars.Revoke")
		cover(t, "E12", "contract-method", "pillars.Revoke")
		revoke := pack(definition.RevokeMethodName, name)
		var info obj
		get(t, &info, "embedded.pillar.getByName", name)
		// The lock (PillarEpochLockTime) and the revoke window repeat for as
		// long as the pillar exists. The refusal is tried only when at least a
		// minute of lock is left, so that the call is executed well inside it
		// whatever the earlier cases took; that state always comes round.
		var left int64
		eventually(t, 6*time.Minute, "the pillar is locked with at least a minute left", func() bool {
			get(t, &info, "embedded.pillar.getByName", name)
			fmt.Sscan(str(info["revokeCooldown"]), &left)
			return str(info["isRevocable"]) == "false" && left >= 60
		})
		t.Logf("revoke attempted with %d s of lock left", left)
		callFail(t, owner, pillar, revoke, znn, units(0))
		get(t, &info, "embedded.pillar.getByName", name)
		if str(info["revokeTimestamp"]) != "0" {
			t.Fatalf("a revoke refused inside the lock left a revoke time: %v", info)
		}
		eventually(t, 6*time.Minute, "the pillar enters its revoke window", func() bool {
			get(t, &info, "embedded.pillar.getByName", name)
			return str(info["isRevocable"]) == "true"
		})
		before := bal(t, owner.Address, znn)
		revokedAt = ackTime(t, callOK(t, owner, pillar, revoke, znn, units(0)))
		receiveAll(t, owner, 1)
		wantBig(t, "ZNN after the revoke", bal(t, owner.Address, znn), new(big.Int).Add(before, constants.PillarStakeAmount))
		var all obj
		get(t, &all, "embedded.pillar.getAll", 0, 10)
		active := 0
		for _, p := range listOf(all) {
			if str(p.(obj)["revokeTimestamp"]) == "0" {
				active++
			}
		}
		if active != 3 {
			t.Errorf("active pillars after the revoke: %d, want 3 (%v)", active, all)
		}
		callFail(t, owner, pillar, revoke, znn, units(0)) // already revoked
	})

	t.Run("FPI-8_a_revoked_pillars_vote_no_longer_counts", func(t *testing.T) {
		if electorateProject == (types.Hash{}) {
			t.Fatal("FPI-7 did not leave a project with the pillar's vote on it")
		}
		var info obj
		get(t, &info, "embedded.pillar.getByName", name)
		if str(info["revokeTimestamp"]) == "0" {
			t.Fatalf("the pillar %s is not revoked: %v", name, info)
		}
		if n := activePillars(t); n != 3 {
			t.Fatalf("active pillars after the revoke: %d, want 3", n)
		}
		at := updateExecutedAbove(t, delegator, frontierHeight(t))
		var got obj
		get(t, &got, "embedded.accelerator.getProjectById", electorateProject)
		// The case says something only if every tally after the voting
		// window ran with the pillar already revoked. FPI-4 can wait up to
		// twelve minutes before it revokes; if the window ended first, the
		// final tally counted one vote of four active pillars and closed the
		// project, as a node that counts every stored vote would too.
		var project struct {
			CreationTimestamp int64 `json:"creationTimestamp"`
		}
		get(t, &project, "embedded.accelerator.getProjectById", electorateProject)
		created, revoked := project.CreationTimestamp, revokedAt
		if created == 0 || revoked == 0 {
			t.Fatalf("project created at %d, pillar revoked at %d: cannot tell whether the revoke came before the window ended", created, revoked)
		}
		if end := created + constants.AcceleratorProjectVotingPeriod; revoked > end {
			t.Fatalf("the pillar was revoked at %d, %d s after the project's voting window ended at %d: the final tally may have run before the revoke, so this run is inconclusive; run the group again", revoked, revoked-end, end)
		}
		// Voting while the window is open; closed if the window ended first
		// and the final tally ran. Accepted only on the revoked vote.
		switch str(got["status"]) {
		case fmt.Sprint(definition.VotingStatus), fmt.Sprint(definition.ClosedStatus):
			t.Logf("project status %v after the update at momentum %d (window ends at %d, revoked at %d)", got["status"], at, created+constants.AcceleratorProjectVotingPeriod, revoked)
		case fmt.Sprint(definition.ActiveStatus):
			t.Fatalf("project accepted at or before the update at momentum %d on the stored vote of the revoked pillar %s alone; post-spork only the votes of active pillars count", at, name)
		default:
			t.Fatalf("project status after the update at momentum %d: %v", at, got["status"])
		}
		// The stored record keeps the vote: a revoke does not rewrite it.
		breakdownIsOneYes(t, electorateProject, "after the revoke")
	})

	t.Run("FPI-5_delegator_collects_the_reward_of_a_finished_epoch", func(t *testing.T) {
		cover(t, "E1", "contract-method", "pillars.CollectReward")
		var reward obj
		eventually(t, 25*time.Minute, "a delegation reward is credited after an epoch", func() bool {
			get(t, &reward, "embedded.pillar.getUncollectedReward", delegator.Address)
			return bigOf(t, reward["znnAmount"]).Sign() > 0
		})
		// An upper bound that does not come from the node: nobody can be paid
		// more than the delegation pool of an epoch for that epoch. The exact
		// share depends on what each pillar produced, which this case does not
		// model.
		perMomentum, _ := constants.PillarRewardPerMomentum(0)
		pool := new(big.Int).Mul(perMomentum, units(constants.MomentumsPerEpoch))
		epochOK := func(e int64, v *big.Int) string {
			if v.Cmp(pool) > 0 {
				return fmt.Sprintf("%s is more than the delegation pool of an epoch, %s", v, pool)
			}
			return ""
		}
		// One reading of the books, checked here and carried into the collect.
		// collectExactly requires the credit to be backed by the history, so
		// a credit with no epoch behind it fails.
		book := quietBook(t, "pillar", pillar, delegator.Address, "znnAmount")
		for e, v := range book.perEpoch {
			if why := epochOK(e, v); why != "" {
				t.Errorf("delegation reward history, epoch %d: %s", e, why)
			}
		}
		amount := book.credit
		paid := collectExactly(t, delegator, "pillar", pillar, collect, znn, "znnAmount", book, epochOK)
		t.Logf("collected %s ZNN units", paid)
		t.Logf("delegation reward: %s ZNN units; the delegation pool is %s per epoch", amount, pool)
	})

	t.Run("FPI-6_epoch_history_is_recorded", func(t *testing.T) {
		var history, byEpoch obj
		get(t, &history, "embedded.pillar.getPillarEpochHistory", "dev1", 0, 10)
		get(t, &byEpoch, "embedded.pillar.getPillarsHistoryByEpoch", 0, 0, 10)
		if count(t, history, "count") < 1 || count(t, byEpoch, "count") < 3 {
			t.Errorf("epoch history after a finished epoch: dev1 has %v entries, epoch 0 lists %v pillars, want at least 1 and 3", history["count"], byEpoch["count"])
		}
	})
}

func TestFastSentinel(t *testing.T) {
	fastGroup(t)
	a := fundFrom(t, net.Key(8), 118, 5010, 50100)
	sentinel := types.SentinelContract
	pack := func(name string) []byte { return definition.ABISentinel.PackMethodPanic(name) }

	t.Run("FSE-1_deposit_then_withdraw_qsr", func(t *testing.T) {
		cover(t, "E1", "contract-method", "sentinel.WithdrawQsr", "sentinel.DepositQsr")
		before := bal(t, a.Address, qsr)
		callOK(t, a, sentinel, pack(definition.DepositQsrMethodName), qsr, coins(10))
		callOK(t, a, sentinel, pack(definition.WithdrawQsrMethodName), znn, units(0))
		receiveAll(t, a, 1)
		wantBig(t, "QSR after the withdraw", bal(t, a.Address, qsr), before)
	})

	t.Run("FSE-2_revoke_in_the_window_returns_the_stake", func(t *testing.T) {
		cover(t, "E1", "contract-method", "sentinel.Revoke")
		cover(t, "E12", "contract-method", "sentinel.Revoke")
		znnBefore, qsrBefore := bal(t, a.Address, znn), bal(t, a.Address, qsr)
		callOK(t, a, sentinel, pack(definition.DepositQsrMethodName), qsr, constants.SentinelQsrDepositAmount)
		callOK(t, a, sentinel, pack(definition.RegisterSentinelMethodName), znn, constants.SentinelZnnRegisterAmount)
		var info obj
		eventually(t, 6*time.Minute, "the sentinel enters its revoke window", func() bool {
			get(t, &info, "embedded.sentinel.getByOwner", a.Address)
			return str(info["isRevocable"]) == "true"
		})
		res := callOK(t, a, sentinel, pack(definition.RevokeSentinelMethodName), znn, units(0))
		receiveAll(t, a, len(res.Receive.DescendantBlocks))
		wantBig(t, "ZNN after the revoke", bal(t, a.Address, znn), znnBefore)
		wantBig(t, "QSR after the revoke", bal(t, a.Address, qsr), qsrBefore)
		get(t, &info, "embedded.sentinel.getByOwner", a.Address)
		if str(info["active"]) == "true" {
			t.Errorf("sentinel still active after the revoke: %v", info)
		}
		callFail(t, a, sentinel, pack(definition.RevokeSentinelMethodName), znn, units(0)) // already revoked
	})
}

func TestFastAccelerator(t *testing.T) {
	fastGroup(t)
	a := newAccount(t, 120, 10, 10, 2000)
	az := types.AcceleratorContract
	pack := func(name string, args ...interface{}) []byte {
		return definition.ABIAccelerator.PackMethodPanic(name, args...)
	}
	owners := map[string]uint32{"dev1": IdxOwner1, "dev2": IdxOwner2, "dev3": IdxOwner3}
	voteAll := func(t *testing.T, id types.Hash) {
		t.Helper()
		for name, idx := range owners {
			callOK(t, net.Key(idx), az, pack(definition.VoteByNameMethodName, id, name, definition.VoteYes), znn, units(0))
		}
	}
	// The contract acts on votes when it is updated. Pillars send the update
	// by themselves; the driver also sends one, and a refusal for being too
	// soon after the last update is expected.
	// update reports whether the driver's own Update call was executed. The
	// contract refusing it (status failed: too soon) is expected; any other
	// error, a refusal at publish or a receipt the endpoints disagree on,
	// fails the case.
	update := func(t *testing.T) bool {
		t.Helper()
		ok, _ := acceleratorUpdate(t, a)
		return ok
	}
	var project types.Hash

	t.Run("FAZ-1_project_accepted_by_the_pillars", func(t *testing.T) {
		project = callOK(t, a, az, pack(definition.CreateProjectMethodName, "e2e fast "+runTag, "funded by the driver", "e2e.test", coins(10), coins(100)), znn, constants.ProjectCreationAmount).Send.Hash
		voteAll(t, project)
		var got obj
		updated := false
		eventually(t, 6*time.Minute, "the project is accepted", func() bool {
			updated = update(t) || updated
			get(t, &got, "embedded.accelerator.getProjectById", project)
			return str(got["status"]) == fmt.Sprint(definition.ActiveStatus)
		})
		if updated {
			cover(t, "E1", "contract-method", "accelerator.Update")
		}
	})

	t.Run("FAZ-2_phase_added_updated_voted_and_paid", func(t *testing.T) {
		cover(t, "E1", "contract-method", "accelerator.AddPhase", "accelerator.UpdatePhase")
		cover(t, "E3", "contract-method", "accelerator.AddPhase")
		// The project is accepted and has no phase, so the owner may add one
		// (just below); the same phase from someone else may not.
		addPhase := pack(definition.AddPhaseMethodName, project, "phase one", "first", "e2e.test", coins(5), coins(50))
		callFail(t, net.Key(IdxOwner1), az, addPhase, znn, units(0)) // not the project owner
		var refusedFor obj
		get(t, &refusedFor, "embedded.accelerator.getProjectById", project)
		if ids, _ := refusedFor["phaseIds"].([]interface{}); len(ids) != 0 || len(listOfKey(refusedFor, "phases")) != 0 || str(refusedFor["status"]) != fmt.Sprint(definition.ActiveStatus) {
			t.Fatalf("after a stranger's refused AddPhase the project must be accepted with no phase: %v", refusedFor)
		}
		znnBefore, qsrBefore := bal(t, a.Address, znn), bal(t, a.Address, qsr)
		phase := callOK(t, a, az, addPhase, znn, units(0)).Send.Hash
		// One pillar votes on the phase as first proposed.
		callOK(t, net.Key(IdxOwner1), az, pack(definition.VoteByNameMethodName, phase, "dev1", definition.VoteYes), znn, units(0))
		var votes obj
		get(t, &votes, "embedded.accelerator.getVoteBreakdown", phase)
		if str(votes["yes"]) != "1" || str(votes["total"]) != "1" {
			t.Fatalf("votes on the phase before it is revised: %v", votes)
		}
		// Revising a phase replaces it: a new id, no votes carried over, and
		// the revised amounts are what gets paid.
		revised := callOK(t, a, az, pack(definition.UpdatePhaseMethodName, project, "phase one", "first, revised", "e2e.test", coins(6), coins(60)), znn, units(0)).Send.Hash
		var got obj
		get(t, &got, "embedded.accelerator.getProjectById", project)
		phases, _ := got["phases"].([]interface{})
		if len(phases) != 1 {
			t.Fatalf("phases of the project: %v", got["phases"])
		}
		current := types.HexToHashPanic(str(phases[0].(obj)["phase"].(obj)["id"]))
		if current == phase || current != revised {
			t.Fatalf("phase id after the revision is %s; want the id of the revising block %s, not the original %s", current, revised, phase)
		}
		get(t, &votes, "embedded.accelerator.getVoteBreakdown", current)
		if str(votes["total"]) != "0" {
			t.Fatalf("the revised phase starts with votes: %v", votes)
		}
		var p0 obj
		get(t, &p0, "embedded.accelerator.getPhaseById", current)
		if ph := p0["phase"].(obj); str(ph["znnFundsNeeded"]) != coins(6).String() || str(ph["qsrFundsNeeded"]) != coins(60).String() || str(ph["status"]) != fmt.Sprint(definition.VotingStatus) {
			t.Fatalf("revised phase: %v", ph)
		}
		// The payout comes from whichever update executes it: a pillar's,
		// which no driver account signs, or the driver's own. Announce it, so
		// the two sends are owed whoever triggered them, and nothing else is.
		// Both are made by one receive of an update call to the accelerator.
		updateCall := pack(definition.UpdateMethodName)
		// Each payout carries the id of the phase it pays (accelerator.go).
		net.Expect(a.Address, az, znn, coins(6), updateCall, "FAZ-2 "+current.String(), current.Bytes())
		net.Expect(a.Address, az, qsr, coins(60), updateCall, "FAZ-2 "+current.String(), current.Bytes())
		voteAll(t, current)
		eventually(t, 6*time.Minute, "the phase is paid", func() bool {
			update(t)
			var p obj
			get(t, &p, "embedded.accelerator.getPhaseById", current)
			return str(p["phase"].(obj)["status"]) == fmt.Sprint(definition.PaidStatus)
		})
		receiveAll(t, a, 2)
		wantBig(t, "ZNN paid for the phase", bal(t, a.Address, znn), new(big.Int).Add(znnBefore, coins(6)))
		wantBig(t, "QSR paid for the phase", bal(t, a.Address, qsr), new(big.Int).Add(qsrBefore, coins(60)))
	})
}

func TestFastBridgeAdmin(t *testing.T) {
	fastGroup(t)
	admin := net.Key(9) // constants.InitialBridgeAdministrator on the test build
	stranger := newAccount(t, 122, 0, 0, 1500)
	callOK(t, net.Key(IdxFunder), types.PlasmaContract, definition.ABIPlasma.PackMethodPanic(definition.FuseMethodName, admin.Address), qsr, coins(3000))
	bridge := types.BridgeContract
	pack := func(name string, args ...interface{}) []byte {
		return definition.ABIBridge.PackMethodPanic(name, args...)
	}
	const class, chain = uint32(2), uint32(31337)
	contract := "0x" + strings.Repeat("ab", 20)
	tokenAddr := "0x" + strings.Repeat("cd", 20)
	setNetwork := func(class, chain uint32, name, contract, meta string) []byte {
		return pack(definition.SetNetworkMethodName, class, chain, name, contract, meta)
	}
	setPair := func(zts types.ZenonTokenStandard, owned bool, fee, delay uint32, meta string) []byte {
		return pack(definition.SetTokenPairMethod, class, chain, zts, tokenAddr, true, true, owned, units(1), fee, delay, meta)
	}

	t.Run("FB-1_administrator_is_the_drivers_account", func(t *testing.T) {
		var info obj
		get(t, &info, "embedded.bridge.getBridgeInfo")
		if str(info["administrator"]) != admin.Address.String() {
			t.Fatalf("bridge administrator is %v, want %s", info["administrator"], admin.Address)
		}
	})

	t.Run("FB-2_set_network", func(t *testing.T) {
		cover(t, "E1", "contract-method", "bridge.SetNetwork")
		cover(t, "E2", "contract-method", "bridge.SetNetwork")
		cover(t, "E3", "contract-method", "bridge.SetNetwork")
		cover(t, "E6", "contract-method", "bridge.SetNetwork")
		callFail(t, stranger, bridge, setNetwork(class, chain, "e2e-net", contract, "{}"), znn, units(0), watch("embedded.bridge.getAllNetworks", 0, 10))
		callReject(t, constants.ErrInvalidNetworkName.Error(), admin, bridge, setNetwork(class, chain, "ab", contract, "{}"), znn, units(0))
		callReject(t, constants.ErrInvalidNetworkName.Error(), admin, bridge, setNetwork(class, chain, strings.Repeat("n", 33), contract, "{}"), znn, units(0))
		callReject(t, constants.ErrForbiddenParam.Error(), admin, bridge, setNetwork(0, chain, "e2e-net", contract, "{}"), znn, units(0))
		callReject(t, constants.ErrForbiddenParam.Error(), admin, bridge, setNetwork(class, 0, "e2e-net", contract, "{}"), znn, units(0))
		callReject(t, constants.ErrInvalidContractAddress.Error(), admin, bridge, setNetwork(class, chain, "e2e-net", "not an address", "{}"), znn, units(0))
		callReject(t, constants.ErrInvalidJsonContent.Error(), admin, bridge, setNetwork(class, chain, "e2e-net", contract, "not json"), znn, units(0))
		callOK(t, admin, bridge, setNetwork(class, chain, "e2e-net", contract, "{}"), znn, units(0))
		var got, all obj
		get(t, &got, "embedded.bridge.getNetworkInfo", class, chain)
		get(t, &all, "embedded.bridge.getAllNetworks", 0, 10)
		if str(got["name"]) != "e2e-net" || str(all["count"]) != "1" {
			t.Errorf("network read back: %v, count %v", got, all["count"])
		}
	})

	t.Run("FB-3_set_token_pair", func(t *testing.T) {
		cover(t, "E1", "contract-method", "bridge.SetTokenPair")
		cover(t, "E2", "contract-method", "bridge.SetTokenPair")
		cover(t, "E3", "contract-method", "bridge.SetTokenPair")
		forbidden := constants.ErrForbiddenParam.Error()
		callFail(t, stranger, bridge, setPair(znn, false, 100, 2, "{}"), znn, units(0), watch("embedded.bridge.getNetworkInfo", class, chain))
		callReject(t, forbidden, admin, bridge, setPair(znn, true, 100, 2, "{}"), znn, units(0)) // ZNN cannot be owned by the bridge
		callReject(t, forbidden, admin, bridge, setPair(znn, false, constants.MaximumFee+1, 2, "{}"), znn, units(0))
		callReject(t, forbidden, admin, bridge, setPair(znn, false, 100, 0, "{}"), znn, units(0))
		callReject(t, forbidden, admin, bridge, setPair(types.ZeroTokenStandard, false, 100, 2, "{}"), znn, units(0))
		callReject(t, constants.ErrInvalidJsonContent.Error(), admin, bridge, setPair(znn, false, 100, 2, "nope"), znn, units(0))
		// Setting a token pair is time-challenged: the first call opens the
		// challenge, and the same call applies it once the soft delay is over.
		cover(t, "E12", "contract-method", "bridge.SetTokenPair")
		good := setPair(znn, false, constants.MaximumFee, 2, "{}") // fee exactly at the maximum
		opened := callOK(t, admin, bridge, good, znn, units(0))
		var got, security, challenges obj
		get(t, &got, "embedded.bridge.getNetworkInfo", class, chain)
		if pairs, _ := got["tokenPairs"].([]interface{}); len(pairs) != 0 {
			// P11 runs on a fresh chain, where no challenge can be open yet.
			t.Fatalf("the first call applied the token pair without waiting for the challenge: %v", pairs)
		}
		get(t, &challenges, "embedded.bridge.getTimeChallengesInfo")
		open := listOf(challenges)
		if len(open) != 1 || str(open[0].(obj)["MethodName"]) != "SetTokenPair" ||
			str(open[0].(obj)["ChallengeStartHeight"]) != fmt.Sprint(opened.Receive.MomentumAcknowledged.Height) {
			t.Fatalf("open time challenges after the first call: %v; want one for SetTokenPair started at height %d", challenges, opened.Receive.MomentumAcknowledged.Height)
		}
		callFail(t, admin, bridge, good, znn, units(0), watch("embedded.bridge.getNetworkInfo", class, chain)) // the delay is not over
		get(t, &security, "embedded.bridge.getSecurityInfo")
		var delay uint64
		fmt.Sscan(str(security["softDelay"]), &delay)
		// The delay is the one compiled into the build, not whatever the node says.
		if delay != constants.MinSoftDelay {
			t.Fatalf("soft delay of a fresh chain is %d momentums, the build's minimum is %d", delay, constants.MinSoftDelay)
		}
		// The boundary, from vm/embedded/implementation TimeChallenge: with the
		// challenge started at height S, a call the contract executes on
		// frontier height h is refused while h <= S+delay and applies from
		// h = S+delay+1. One call is published per momentum around that
		// height, and each is judged by the height its receive acknowledges:
		// the one at S+delay must fail and the one at S+delay+1 must succeed.
		start := opened.Receive.MomentumAcknowledged.Height
		edge := start + delay
		var sent []*nom.AccountBlock
		for at := edge - 2; at <= edge; at++ {
			if err := net.WaitHeight(at, 10*time.Minute); err != nil {
				t.Fatal(err)
			}
			blk, err := net.Send(admin, &nom.AccountBlock{BlockType: nom.BlockTypeUserSend, ToAddress: bridge, Data: good, TokenStandard: znn, Amount: units(0)}, nil)
			if err != nil {
				t.Fatalf("publishing the call at height %d: %v", at, err)
			}
			sent = append(sent, blk)
		}
		// When the pair is installed is observed while the three calls are
		// answered. A getter reads the contract's newest state, which already
		// holds a receive that is not yet in a momentum and not yet shown as
		// paired with its send. So each reading of the pair list is tied to
		// the contract's own chain: the bridge's newest block, height and
		// hash, is read before and after, and the reading counts only if it
		// did not change. Once the receives are known, each reading's block
		// is checked to be the bridge's block at that height, and the reading
		// is judged by whether the applying receive was on the chain then.
		type reading struct {
			chainHeight uint64
			chainHash   types.Hash
			pairs       int
			list        []interface{}
		}
		// The pair as it was set, every field, with its JSON type
		// (TokenPairMarshall in vm/embedded/definition/bridge.go).
		pairsAsSet := func(list []interface{}) string {
			if len(list) != 1 {
				return fmt.Sprintf("%d pairs: %v", len(list), list)
			}
			return pairAsSet(list[0], tokenAddr)
		}
		bridgeTip := func() (uint64, types.Hash) {
			var tip *api.AccountBlock
			get(t, &tip, "ledger.getFrontierAccountBlock", bridge)
			if tip == nil || tip.Height == 0 || tip.Address != bridge || tip.Hash == (types.Hash{}) {
				t.Fatalf("the bridge contract has no newest block: %+v", tip)
			}
			return tip.Height, tip.Hash
		}
		answered := func() int {
			n := 0
			for _, blk := range sent {
				if send, err := net.Block(0, blk.Hash); err == nil && send != nil && send.PairedAccountBlock != nil && send.ConfirmationDetail != nil {
					n++
				}
			}
			return n
		}
		var readings []reading
		read := func() {
			height, hash := bridgeTip()
			var info obj
			get(t, &info, "embedded.bridge.getNetworkInfo", class, chain)
			list, isList := info["tokenPairs"].([]interface{})
			if !isList || str(info["networkClass"]) != fmt.Sprint(class) || str(info["chainId"]) != fmt.Sprint(chain) {
				t.Fatalf("network info read during the boundary has no token pair list or is about another network: %v", info)
			}
			if h2, hash2 := bridgeTip(); h2 == height && hash2 == hash {
				readings = append(readings, reading{height, hash, len(list), list})
			}
		}
		for deadline := time.Now().Add(4 * time.Minute); ; time.Sleep(300 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("the three calls around the boundary were not all answered in 4 minutes")
			}
			read()
			if answered() == len(sent) {
				break
			}
		}
		// The state on the bridge's newest block once every call is answered.
		for i := 0; i < 3; i++ {
			read()
		}
		atEdge, afterEdge, applied := false, false, false
		var seen []string
		var refusalAt, appliedAt uint64 // heights on the bridge's chain of the boundary refusal and of the applying receive
		var appliedHash types.Hash
		for _, blk := range sent {
			res, err := net.WaitContract(blk.Hash, wait)
			if err != nil {
				t.Fatal(err)
			}
			h := res.Receive.MomentumAcknowledged.Height
			seen = append(seen, fmt.Sprintf("%d:%d", h, res.Status))
			switch {
			case applied:
				// After the pair is applied the same call opens a new challenge; not judged.
			case h <= edge && res.Status != StatusFail:
				t.Fatalf("the call executed on height %d was not refused; the challenge started at %d with delay %d, so it is due from %d", h, start, delay, edge+1)
			case h <= edge:
				if h == edge {
					atEdge, refusalAt = true, res.Receive.Height
				}
			case res.Status != StatusSuccess:
				t.Fatalf("the call executed on height %d was refused; the challenge started at %d with delay %d, so it is due from %d", h, start, delay, edge+1)
			default:
				afterEdge, applied = h == edge+1, true
				appliedAt, appliedHash = res.Receive.Height, res.Receive.Hash
			}
		}
		// Every call was judged above by the height it executed on, so a
		// wrong refusal or a wrong success has already failed the case. What
		// is left is timing: the driver does not choose the height a call
		// executes on, and calls that missed one side of the boundary say
		// nothing about the contract. That run is inconclusive.
		if !atEdge || !afterEdge {
			t.Fatalf("inconclusive, run the group again: no call executed exactly on height %d (refusal) and on %d (success), so the boundary was not observed; every call was judged by its height and none contradicts the delay (height:status %v)", edge, edge+1, seen)
		}
		// Each reading's block must be the bridge's block at that height.
		chainAt := map[uint64]types.Hash{}
		for _, r := range readings {
			if _, ok := chainAt[r.chainHeight]; ok {
				continue
			}
			var page struct {
				List []*api.AccountBlock `json:"list"`
			}
			get(t, &page, "ledger.getAccountBlocksByHeight", bridge, r.chainHeight, 1)
			if len(page.List) != 1 || page.List[0] == nil || page.List[0].Height != r.chainHeight || page.List[0].Address != bridge {
				t.Fatalf("the bridge's block at height %d reads as %v", r.chainHeight, page.List)
			}
			chainAt[r.chainHeight] = page.List[0].Hash
		}
		if chainAt[appliedAt] != (types.Hash{}) && chainAt[appliedAt] != appliedHash {
			t.Fatalf("the bridge's block at height %d is %s; the applying receive is %s", appliedAt, chainAt[appliedAt], appliedHash)
		}
		// Every reading is judged; the two that decide are the one on the
		// block just before the applying receive, which must show no pair,
		// and the one on the applying receive, which must show exactly the
		// pair as it was set.
		sawBefore, sawAt := false, false
		for _, r := range readings {
			if chainAt[r.chainHeight] != r.chainHash {
				t.Fatalf("a reading was taken on bridge block %s at height %d; the bridge's block at that height is %s", r.chainHash, r.chainHeight, chainAt[r.chainHeight])
			}
			if (r.pairs != 0) != (r.chainHeight >= appliedAt) {
				t.Fatalf("%d token pair(s) were installed with the bridge's chain at height %d; the applying receive is block %d of that chain", r.pairs, r.chainHeight, appliedAt)
			}
			if r.chainHeight >= appliedAt {
				if why := pairsAsSet(r.list); why != "" {
					t.Fatalf("with the bridge's chain at height %d the token pairs are not the pair as it was set: %s", r.chainHeight, why)
				}
			}
			sawBefore = sawBefore || r.chainHeight == appliedAt-1
			sawAt = sawAt || r.chainHeight == appliedAt && r.chainHash == appliedHash
		}
		if refusalAt >= appliedAt {
			t.Fatalf("the refusal is block %d of the bridge's chain and the applying receive block %d", refusalAt, appliedAt)
		}
		// The getters read the contract's newest state; no RPC reads it as of
		// a given block. So the two decisive readings depend on the polling
		// catching each block between its own two tip reads, and when the
		// applying receive follows the block before it closely, that can
		// miss. Every reading taken was judged above; a miss is inconclusive.
		if !sawBefore || !sawAt {
			t.Fatalf("inconclusive, run the group again: the pair list was not read both on the bridge's block just before the applying receive (block %d) and on that receive itself (block %d, %s); no reading taken contradicts the delay (readings: %+v)", appliedAt-1, appliedAt, appliedHash, readings)
		}
		get(t, &got, "embedded.bridge.getNetworkInfo", class, chain)
		pairs, _ := got["tokenPairs"].([]interface{})
		if len(pairs) != 1 {
			t.Fatalf("token pairs read back: %v", got["tokenPairs"])
		}
		// Every field of the pair as it was set, with its type.
		if why := pairAsSet(pairs[0], tokenAddr); why != "" {
			t.Errorf("token pair read back: %s", why)
		}
	})

	t.Run("FB-4_metadata", func(t *testing.T) {
		cover(t, "E1", "contract-method", "bridge.SetNetworkMetadata", "bridge.SetBridgeMetadata")
		cover(t, "E3", "contract-method", "bridge.SetNetworkMetadata", "bridge.SetBridgeMetadata")
		callFail(t, stranger, bridge, pack(definition.SetNetworkMetadataMethodName, class, chain, `{"a":1}`), znn, units(0), watch("embedded.bridge.getNetworkInfo", class, chain))
		callFail(t, stranger, bridge, pack(definition.SetBridgeMetadataMethodName, `{"b":2}`), znn, units(0), watch("embedded.bridge.getBridgeInfo"))
		callOK(t, admin, bridge, pack(definition.SetNetworkMetadataMethodName, class, chain, `{"a":1}`), znn, units(0))
		callOK(t, admin, bridge, pack(definition.SetBridgeMetadataMethodName, `{"b":2}`), znn, units(0))
		var netInfo, info obj
		get(t, &netInfo, "embedded.bridge.getNetworkInfo", class, chain)
		get(t, &info, "embedded.bridge.getBridgeInfo")
		if str(netInfo["metadata"]) != `{"a":1}` || str(info["metadata"]) != `{"b":2}` {
			t.Errorf("metadata read back: network %v, bridge %v", netInfo["metadata"], info["metadata"])
		}
	})

	t.Run("FB-5_orchestrator_info", func(t *testing.T) {
		cover(t, "E1", "contract-method", "bridge.SetOrchestratorInfo")
		cover(t, "E2", "contract-method", "bridge.SetOrchestratorInfo")
		cover(t, "E3", "contract-method", "bridge.SetOrchestratorInfo")
		orch := func(window uint64, threshold, confirmations, momentumTime uint32) []byte {
			return pack(definition.SetOrchestratorInfoMethodName, window, threshold, confirmations, momentumTime)
		}
		callReject(t, constants.ErrForbiddenParam.Error(), admin, bridge, orch(0, 1, 1, 10), znn, units(0))
		callReject(t, constants.ErrForbiddenParam.Error(), admin, bridge, orch(10, 0, 1, 10), znn, units(0))
		callFail(t, stranger, bridge, orch(10, 1, 1, 10), znn, units(0), watch("embedded.bridge.getOrchestratorInfo"))
		callOK(t, admin, bridge, orch(10, 1, 1, 10), znn, units(0))
		var got obj
		get(t, &got, "embedded.bridge.getOrchestratorInfo")
		if str(got["windowSize"]) != "10" || str(got["confirmationsToFinality"]) != "1" {
			t.Errorf("orchestrator info read back: %v", got)
		}
	})

	t.Run("FB-6_remove_token_pair_and_network", func(t *testing.T) {
		cover(t, "E1", "contract-method", "bridge.RemoveTokenPair", "bridge.RemoveNetwork")
		cover(t, "E3", "contract-method", "bridge.RemoveTokenPair", "bridge.RemoveNetwork")
		removePair := pack(definition.RemoveTokenPairMethodName, class, chain, znn, tokenAddr)
		removeNet := pack(definition.RemoveNetworkMethodName, class, chain)
		callFail(t, stranger, bridge, removePair, znn, units(0), watch("embedded.bridge.getNetworkInfo", class, chain))
		callFail(t, stranger, bridge, removeNet, znn, units(0), watch("embedded.bridge.getNetworkInfo", class, chain))
		callOK(t, admin, bridge, removePair, znn, units(0))
		var got, all obj
		get(t, &got, "embedded.bridge.getNetworkInfo", class, chain)
		if pairs, _ := got["tokenPairs"].([]interface{}); len(pairs) != 0 {
			t.Errorf("token pairs after removal: %v", got["tokenPairs"])
		}
		callOK(t, admin, bridge, removeNet, znn, units(0))
		get(t, &all, "embedded.bridge.getAllNetworks", 0, 10)
		if str(all["count"]) != "0" {
			t.Errorf("networks after removal: %v", all)
		}
	})

	t.Run("FB-7_halt_and_unhalt", func(t *testing.T) {
		cover(t, "E1", "contract-method", "bridge.Halt", "bridge.Unhalt")
		cover(t, "E3", "contract-method", "bridge.Halt", "bridge.Unhalt")
		cover(t, "E4", "contract-method", "bridge.Halt", "bridge.Unhalt")
		halt, unhalt := pack(definition.HaltMethodName, ""), pack(definition.UnhaltMethodName)
		halted := func() string {
			var info obj
			get(t, &info, "embedded.bridge.getBridgeInfo")
			return str(info["halted"])
		}
		callFail(t, admin, bridge, unhalt, znn, units(0), watch("embedded.bridge.getBridgeInfo"))  // not halted
		callFail(t, stranger, bridge, halt, znn, units(0), watch("embedded.bridge.getBridgeInfo")) // a stranger needs the TSS signature
		callOK(t, admin, bridge, halt, znn, units(0))
		if halted() != "true" {
			t.Fatalf("bridge not halted after the administrator's halt")
		}
		callFail(t, admin, bridge, halt, znn, units(0), watch("embedded.bridge.getBridgeInfo")) // already halted
		callFail(t, stranger, bridge, unhalt, znn, units(0), watch("embedded.bridge.getBridgeInfo"))
		callOK(t, admin, bridge, unhalt, znn, units(0))
		if halted() != "false" {
			t.Errorf("bridge still halted after the administrator's unhalt")
		}
	})

	// FB-8..FB-15 stay in this group because the bridge is a singleton:
	// guardians, TSS bootstrap and rotation, wrap/update, unwrap/redeem/revoke
	// on locked and owned pairs, the TSS-signed halt and unhalt window, and
	// emergency recovery, ending with a working bridge again.
	guardians := make([]*wallet.KeyPair, constants.MinGuardians)
	guardianAddrs := make([]types.Address, constants.MinGuardians)
	for i := range guardians {
		guardians[i] = newAccount(t, uint32(123+i), 0, 0, 500)
		guardianAddrs[i] = guardians[i].Address
	}
	tss1 := bridgeTssKey(t, "bootstrap")
	tss2 := bridgeTssKey(t, "rotated")
	tss3 := bridgeTssKey(t, "recovered")
	tssWrong := bridgeTssKey(t, "wrong")
	var user *wallet.KeyPair
	var bowZts types.ZenonTokenStandard
	var payableTx types.Hash

	// setPairWait opens the administrator's soft-delay challenge for a pair
	// and applies it once the delay is over. Time challenges are keyed by
	// method name alone, so two pairs cannot have open challenges at once.
	setPairWait := func(t *testing.T, nc, cid uint32, zts types.ZenonTokenStandard, tokAddr string, owned bool, fee, delay uint32) {
		t.Helper()
		data := pack(definition.SetTokenPairMethod, nc, cid, zts, tokAddr, true, true, owned, coins(1), fee, delay, "{}")
		opened := callOK(t, admin, bridge, data, znn, units(0))
		var sec obj
		get(t, &sec, "embedded.bridge.getSecurityInfo")
		edge := opened.Receive.MomentumAcknowledged.Height + bigOf(t, sec["softDelay"]).Uint64() + 1
		if err := net.WaitHeight(edge, 5*time.Minute); err != nil {
			t.Fatal(err)
		}
		callOK(t, admin, bridge, data, znn, units(0))
	}

	t.Run("FB-8_nominate_guardians", func(t *testing.T) {
		cover(t, "E1", "contract-method", "bridge.NominateGuardians")
		cover(t, "E2", "contract-method", "bridge.NominateGuardians")
		cover(t, "E3", "contract-method", "bridge.NominateGuardians")
		cover(t, "E6", "contract-method", "bridge.NominateGuardians")
		cover(t, "E12", "contract-method", "bridge.NominateGuardians")
		cover(t, "E4", "contract-method", "bridge.ProposeAdministrator")
		cover(t, "E2", "error", "vm/constants.ErrInvalidGuardians")
		cover(t, "E2", "error", "vm/constants.ErrForbiddenParam")
		nominate := func(list []types.Address) []byte {
			return pack(definition.NominateGuardiansMethodName, list)
		}
		callReject(t, constants.ErrInvalidGuardians.Error(), admin, bridge, nominate(guardianAddrs[:constants.MinGuardians-1]), znn, units(0))
		tooMany := make([]types.Address, constants.MaxGuardians+1)
		for i := range tooMany {
			binary.BigEndian.PutUint64(tooMany[i][types.AddressSize-8:], uint64(i+1))
		}
		callReject(t, constants.ErrInvalidGuardians.Error(), admin, bridge, nominate(tooMany), znn, units(0))
		duplicated := append([]types.Address{}, guardianAddrs...)
		duplicated[1] = duplicated[0]
		callReject(t, constants.ErrInvalidGuardians.Error(), admin, bridge, nominate(duplicated), znn, units(0)) // dynamic-plasma send rule
		withZero := append([]types.Address{}, guardianAddrs...)
		withZero[2] = types.ZeroAddress
		callReject(t, constants.ErrForbiddenParam.Error(), admin, bridge, nominate(withZero), znn, units(0))
		callFail(t, stranger, bridge, nominate(guardianAddrs), znn, units(0), watch("embedded.bridge.getSecurityInfo"))
		// While an administrator is in place, even a guardian cannot propose one.
		callFail(t, guardians[0], bridge, pack(definition.ProposeAdministratorMethodName, stranger.Address), znn, units(0), watch("embedded.bridge.getSecurityInfo"))

		good := nominate(guardianAddrs)
		opened := callOK(t, admin, bridge, good, znn, units(0))
		var sec, challenges obj
		get(t, &sec, "embedded.bridge.getSecurityInfo")
		if got, _ := sec["guardians"].([]interface{}); len(got) != 0 {
			t.Fatalf("guardians installed without the administrator delay: %v", sec)
		}
		delay := bigOf(t, sec["administratorDelay"]).Uint64()
		if delay != constants.MinAdministratorDelay {
			t.Fatalf("administrator delay is %d, want the build's minimum %d", delay, constants.MinAdministratorDelay)
		}
		start := opened.Receive.MomentumAcknowledged.Height
		var rawChallenges json.RawMessage
		get(t, &rawChallenges, "embedded.bridge.getTimeChallengesInfo")
		if why := stateOf(watch("embedded.bridge.getTimeChallengesInfo"), rawChallenges); why != "" {
			t.Fatalf("invalid time-challenge list: %s (answer %.400s)", why, rawChallenges)
		}
		if err := json.Unmarshal(rawChallenges, &challenges); err != nil {
			t.Fatalf("decode time-challenge list: %v", err)
		}
		// Completed challenges stay listed with a zero ParamsHash (SetTokenPair
		// from FB-3), so check the NominateGuardians entry by method name.
		var nominateChallenge obj
		for _, entry := range listOf(challenges) {
			if str(entry.(obj)["MethodName"]) == definition.NominateGuardiansMethodName {
				nominateChallenge = entry.(obj)
			}
		}
		if nominateChallenge == nil || str(nominateChallenge["ChallengeStartHeight"]) != fmt.Sprint(start) ||
			str(nominateChallenge["ParamsHash"]) == types.ZeroHash.String() {
			t.Fatalf("open time challenges after NominateGuardians: %v", challenges)
		}
		// Judge every call around start+delay by the momentum height it
		// executes on: refused through edge, applied from edge+1 (as FB-3).
		edge := start + delay
		var sent []*nom.AccountBlock
		for at := edge - 2; at <= edge; at++ {
			if err := net.WaitHeight(at, 10*time.Minute); err != nil {
				t.Fatal(err)
			}
			blk, err := net.Send(admin, &nom.AccountBlock{BlockType: nom.BlockTypeUserSend, ToAddress: bridge, Data: good, TokenStandard: znn, Amount: units(0)}, nil)
			if err != nil {
				t.Fatalf("publishing NominateGuardians at height %d: %v", at, err)
			}
			sent = append(sent, blk)
		}
		atEdge, afterEdge, applied := false, false, false
		var seen []string
		for _, blk := range sent {
			res, err := net.WaitContract(blk.Hash, wait)
			if err != nil {
				t.Fatal(err)
			}
			h := res.Receive.MomentumAcknowledged.Height
			seen = append(seen, fmt.Sprintf("%d:%d", h, res.Status))
			switch {
			case applied:
			case h <= edge && res.Status != StatusFail:
				t.Fatalf("NominateGuardians executed at height %d succeeded inside the delay from %d", h, start)
			case h <= edge:
				atEdge = atEdge || h == edge
			case res.Status != StatusSuccess:
				t.Fatalf("NominateGuardians executed at height %d failed after the delay from %d", h, start)
			default:
				applied = true
				afterEdge = h == edge+1
			}
		}
		if !atEdge || !afterEdge {
			t.Fatalf("inconclusive, run the group again: no call executed exactly on height %d and %d (height:status %v)", edge, edge+1, seen)
		}
		get(t, &sec, "embedded.bridge.getSecurityInfo")
		var wantSorted []string
		for _, a := range guardianAddrs {
			wantSorted = append(wantSorted, a.String())
		}
		sort.Strings(wantSorted)
		gotGuardians, _ := sec["guardians"].([]interface{})
		gotVotes, _ := sec["guardiansVotes"].([]interface{})
		if len(gotGuardians) != len(wantSorted) || len(gotVotes) != len(wantSorted) {
			t.Fatalf("security info after the delay: %v", sec)
		}
		for i, want := range wantSorted {
			if str(gotGuardians[i]) != want || str(gotVotes[i]) != types.ZeroAddress.String() {
				t.Errorf("guardian %d reads %v (vote %v), want %s and an empty vote", i, gotGuardians[i], gotVotes[i], want)
			}
		}
	})

	t.Run("FB-9_tss_key_bootstrap_and_rotation", func(t *testing.T) {
		cover(t, "E1", "contract-method", "bridge.ChangeTssECDSAPubKey")
		cover(t, "E2", "contract-method", "bridge.ChangeTssECDSAPubKey")
		cover(t, "E3", "contract-method", "bridge.ChangeTssECDSAPubKey")
		cover(t, "E4", "contract-method", "bridge.ChangeTssECDSAPubKey")
		cover(t, "E6", "contract-method", "bridge.ChangeTssECDSAPubKey")
		cover(t, "E1", "contract-method", "bridge.SetAllowKeyGen")
		cover(t, "E3", "contract-method", "bridge.SetAllowKeyGen")
		cover(t, "E2", "error", "vm/constants.ErrInvalidCompressedECDSAPubKeyLength")
		cover(t, "E6", "error", "vm/constants.ErrInvalidB64Decode", "vm/constants.ErrInvalidCompressedECDSAPubKey")
		changeKey := func(pub, oldSig, newSig string) []byte {
			return pack(definition.ChangeTssECDSAPubKeyMethodName, pub, oldSig, newSig)
		}
		bridgeInfo := func() obj {
			var info obj
			get(t, &info, "embedded.bridge.getBridgeInfo")
			return info
		}
		callReject(t, constants.ErrInvalidB64Decode.Error(), admin, bridge, changeKey("not base64!", "", ""), znn, units(0))
		shortKey := base64.StdEncoding.EncodeToString(make([]byte, constants.CompressedECDSAPubKeyLength-1))
		callReject(t, constants.ErrInvalidCompressedECDSAPubKeyLength.Error(), admin, bridge, changeKey(shortKey, "", ""), znn, units(0))
		offCurve := append([]byte{2}, bytes.Repeat([]byte{0xff}, 32)...) // x >= secp256k1 field prime
		callReject(t, constants.ErrInvalidCompressedECDSAPubKey.Error(), admin, bridge, changeKey(base64.StdEncoding.EncodeToString(offCurve), "", ""), znn, units(0))

		// Before bootstrap, a non-administrator cannot install the first key.
		p1 := compressedTssPub(tss1)
		digest1 := changeTssKeyDigest(t, 0, p1)
		if prod, err := implementation.GetChangePubKeyMessage(definition.ChangeTssECDSAPubKeyMethodName, definition.NoMClass, uint64(net.ChainID), 0, p1); err != nil || !bytes.Equal(prod, digest1) {
			t.Fatalf("change-key digest %x does not match the contract's %x (%v)", digest1, prod, err)
		}
		callFail(t, stranger, bridge, changeKey(p1, signTssDigest(t, tssWrong, digest1), signTssDigest(t, tss1, digest1)), znn, units(0), watch("embedded.bridge.getBridgeInfo"))

		// The administrator bootstraps the first key through the soft delay;
		// this path leaves TssNonce at 0.
		bootstrap := changeKey(p1, "", "")
		opened := callOK(t, admin, bridge, bootstrap, znn, units(0))
		if got := str(bridgeInfo()["compressedTssECDSAPubKey"]); got != "" {
			t.Fatalf("first ChangeTssECDSAPubKey installed the key without waiting: %q", got)
		}
		callFail(t, admin, bridge, bootstrap, znn, units(0), watch("embedded.bridge.getBridgeInfo"))
		var sec obj
		get(t, &sec, "embedded.bridge.getSecurityInfo")
		if err := net.WaitHeight(opened.Receive.MomentumAcknowledged.Height+bigOf(t, sec["softDelay"]).Uint64()+1, 5*time.Minute); err != nil {
			t.Fatal(err)
		}
		callOK(t, admin, bridge, bootstrap, znn, units(0))
		info := bridgeInfo()
		if str(info["compressedTssECDSAPubKey"]) != p1 || str(info["decompressedTssECDSAPubKey"]) != decompressedTssPub(tss1) {
			t.Fatalf("bootstrapped TSS key reads back as %v", info)
		}
		if raw, err := base64.StdEncoding.DecodeString(str(info["decompressedTssECDSAPubKey"])); err != nil || len(raw) != constants.DecompressedECDSAPubKeyLength || raw[0] != 4 {
			t.Fatalf("stored decompressed key is not 65-byte uncompressed form: %x (%v)", raw, err)
		}

		// A correctly dual-signed rotation still needs AllowKeyGen. The same
		// request must be refused before the flag is set and succeed after it.
		p2 := compressedTssPub(tss2)
		digest2 := changeTssKeyDigest(t, 0, p2)
		if prod, err := implementation.GetChangePubKeyMessage(definition.ChangeTssECDSAPubKeyMethodName, definition.NoMClass, uint64(net.ChainID), 0, p2); err != nil || !bytes.Equal(prod, digest2) {
			t.Fatalf("rotation digest %x does not match the contract's %x (%v)", digest2, prod, err)
		}
		oldSig, newSig := signTssDigest(t, tss1, digest2), signTssDigest(t, tss2, digest2)
		rotated := changeKey(p2, oldSig, newSig)
		callFail(t, stranger, bridge, rotated, znn, units(0), watch("embedded.bridge.getBridgeInfo"))
		callFail(t, stranger, bridge, pack(definition.SetAllowKeygenMethodName, true), znn, units(0), watch("embedded.bridge.getBridgeInfo"))
		callOK(t, admin, bridge, pack(definition.SetAllowKeygenMethodName, true), znn, units(0))
		var orch obj
		get(t, &orch, "embedded.bridge.getOrchestratorInfo")
		if str(bridgeInfo()["allowKeyGen"]) != "true" || bigOf(t, orch["allowKeyGenHeight"]).Sign() <= 0 {
			t.Fatalf("SetAllowKeyGen(true) state: bridge %v, orchestrator %v", bridgeInfo(), orch)
		}

		// Key generation ceremony path: old + new key sign the current nonce.
		callFail(t, stranger, bridge, changeKey(p2, signTssDigest(t, tssWrong, digest2), newSig), znn, units(0), watch("embedded.bridge.getBridgeInfo"))
		callFail(t, stranger, bridge, changeKey(p2, oldSig, signTssDigest(t, tss1, digest2)), znn, units(0), watch("embedded.bridge.getBridgeInfo"))
		callOK(t, stranger, bridge, rotated, znn, units(0))
		info = bridgeInfo()
		if str(info["compressedTssECDSAPubKey"]) != p2 || str(info["decompressedTssECDSAPubKey"]) != decompressedTssPub(tss2) ||
			str(info["allowKeyGen"]) != "false" || str(info["tssNonce"]) != "1" {
			t.Fatalf("bridge info after key rotation: %v", info)
		}

		// Re-enable key generation so a replay reaches nonce verification. Both
		// keys sign a new candidate with the spent nonce; no bridge state may move.
		callOK(t, admin, bridge, pack(definition.SetAllowKeygenMethodName, true), znn, units(0))
		pReplay := compressedTssPub(tss3)
		digestReplay := changeTssKeyDigest(t, 0, pReplay)
		replay := changeKey(pReplay, signTssDigest(t, tss2, digestReplay), signTssDigest(t, tss3, digestReplay))
		callFail(t, stranger, bridge, replay, znn, units(0), watch("embedded.bridge.getBridgeInfo"))
		callOK(t, admin, bridge, pack(definition.SetAllowKeygenMethodName, false), znn, units(0))
		if got := str(bridgeInfo()["allowKeyGen"]); got != "false" {
			t.Fatalf("AllowKeyGen was not restored to false after the nonce replay: %s", got)
		}
	})

	if !t.Run("FB-10_wrap_and_update_locked_pairs", func(t *testing.T) {
		cover(t, "E1", "contract-method", "bridge.WrapToken")
		cover(t, "E2", "contract-method", "bridge.WrapToken")
		cover(t, "E5", "contract-method", "bridge.WrapToken")
		cover(t, "E1", "contract-method", "bridge.UpdateWrapRequest")
		cover(t, "E3", "contract-method", "bridge.UpdateWrapRequest")
		cover(t, "E6", "contract-method", "bridge.UpdateWrapRequest")
		cover(t, "E6", "error", "vm/constants.ErrInvalidECDSASignature")
		for _, item := range []string{
			"BridgeApi.GetWrapTokenRequestById", "BridgeApi.GetAllWrapTokenRequests",
			"BridgeApi.GetAllWrapTokenRequestsByToAddress", "BridgeApi.GetAllWrapTokenRequestsByToAddressNetworkClassAndChainId",
			"BridgeApi.GetAllUnsignedWrapTokenRequests", "BridgeApi.GetFeeTokenPair",
		} {
			cover(t, "E1", "rpc-method", item)
		}
		const nomChain = uint32(99)
		nomContract := "0x" + strings.Repeat("12", 20)
		nomTokenAddr := "0x" + strings.Repeat("34", 20)
		callOK(t, admin, bridge, setNetwork(class, chain, "e2e-evm", contract, "{}"), znn, units(0))
		callOK(t, admin, bridge, setNetwork(definition.NoMClass, nomChain, "e2e-nom", nomContract, "{}"), znn, units(0))
		setPairWait(t, class, chain, znn, tokenAddr, false, 250, 8)
		setPairWait(t, definition.NoMClass, nomChain, znn, nomTokenAddr, false, 250, 8)

		user = newAccount(t, 128, 80, 5, 2000)
		evmDest := "0xAbCdEf0123456789AbCdEf0123456789AbCdEf01"
		wrap := func(nc, cid uint32, to string) []byte {
			return pack(definition.WrapTokenMethodName, nc, cid, to)
		}
		beforeMin := bal(t, user.Address, znn)
		callFail(t, user, bridge, wrap(class, chain, evmDest), znn, sub(coins(1), units(1))) // below minAmount
		receiveAll(t, user, 1)
		wantBig(t, "user ZNN after the below-minimum refund", bal(t, user.Address, znn), beforeMin)

		amount := coins(10)
		fee := new(big.Int).Div(new(big.Int).Mul(amount, big.NewInt(250)), big.NewInt(int64(constants.MaximumFee)))
		netAmount := sub(amount, fee)
		userBefore := bal(t, user.Address, znn)
		bridgeBefore := bal(t, bridge, znn)
		wrapped := callOK(t, user, bridge, wrap(class, chain, evmDest), znn, amount)
		wantBig(t, "user ZNN locked in the bridge", bal(t, user.Address, znn), sub(userBefore, amount))
		wantBig(t, "bridge ZNN balance", bal(t, bridge, znn), add(bridgeBefore, amount))

		id := wrapped.Send.Hash
		var req obj
		get(t, &req, "embedded.bridge.getWrapTokenRequestById", id)
		if str(req["id"]) != id.String() || str(req["networkClass"]) != "2" || str(req["chainId"]) != "31337" ||
			str(req["toAddress"]) != strings.ToLower(evmDest) || str(req["tokenStandard"]) != znn.String() ||
			!strings.EqualFold(str(req["tokenAddress"]), tokenAddr) || str(req["amount"]) != amount.String() ||
			str(req["fee"]) != fee.String() || str(req["signature"]) != "" ||
			str(req["creationMomentumHeight"]) != fmt.Sprint(wrapped.Receive.MomentumAcknowledged.Height) {
			t.Fatalf("wrap request read back: %v", req)
		}
		var all, unsigned, byAddr, byNet obj
		get(t, &all, "embedded.bridge.getAllWrapTokenRequests", 0, 10)
		get(t, &unsigned, "embedded.bridge.getAllUnsignedWrapTokenRequests", 0, 10)
		get(t, &byAddr, "embedded.bridge.getAllWrapTokenRequestsByToAddress", evmDest, 0, 10)
		get(t, &byNet, "embedded.bridge.getAllWrapTokenRequestsByToAddressNetworkClassAndChainId", evmDest, class, chain, 0, 10)
		for _, tc := range []struct {
			name string
			page obj
		}{{"all", all}, {"unsigned", unsigned}, {"by address", byAddr}, {"by network", byNet}} {
			rows := listOf(tc.page)
			if str(tc.page["count"]) != "1" || len(rows) != 1 {
				t.Fatalf("wrap request list %s: %v", tc.name, tc.page)
			}
			row, ok := rows[0].(obj)
			if !ok || str(row["id"]) != id.String() {
				t.Fatalf("wrap request list %s returned %v, want id %s", tc.name, rows[0], id)
			}
		}
		var fees obj
		get(t, &fees, "embedded.bridge.getFeeTokenPair", znn)
		if str(fees["accumulatedFee"]) != fee.String() {
			t.Fatalf("accumulated ZNN fee: %v, want %s", fees["accumulatedFee"], fee)
		}

		// UpdateWrapRequest: anyone may attach the current TSS key's signature.
		callReject(t, constants.ErrInvalidECDSASignature.Error(), user, bridge,
			pack(definition.UpdateWrapRequestMethodName, id, strings.Repeat("A", constants.ECDSASignatureStringMaxLength+1)), znn, units(0))
		digest := wrapRequestDigest(t, class, chain, contract, id, evmDest, tokenAddr, netAmount)
		contractAddr := ecommon.HexToAddress(contract)
		if prod, err := implementation.GetWrapTokenRequestMessage(&definition.WrapTokenRequest{
			NetworkClass: class, ChainId: chain, Id: id, ToAddress: strings.ToLower(evmDest),
			TokenAddress: tokenAddr, Amount: amount, Fee: fee,
		}, &contractAddr); err != nil || !bytes.Equal(prod, digest) {
			t.Fatalf("wrap digest %x does not match the contract's %x (%v)", digest, prod, err)
		}
		callFail(t, user, bridge, pack(definition.UpdateWrapRequestMethodName, id, signTssDigest(t, tss1, digest)), znn, units(0),
			watch("embedded.bridge.getWrapTokenRequestById", id))
		sig := signTssDigest(t, tss2, digest)
		callOK(t, stranger, bridge, pack(definition.UpdateWrapRequestMethodName, id, sig), znn, units(0))
		get(t, &req, "embedded.bridge.getWrapTokenRequestById", id)
		get(t, &unsigned, "embedded.bridge.getAllUnsignedWrapTokenRequests", 0, 10)
		unsignedRows, isList := unsigned["list"].([]interface{})
		if str(req["signature"]) != sig || str(unsigned["count"]) != "0" || !isList || len(unsignedRows) != 0 {
			t.Fatalf("wrap request after UpdateWrapRequest: %v, unsigned list %v", req, unsigned)
		}

		// A second network of NoM class exercises the SHA3-256 digest branch.
		nomDest := "0x" + strings.Repeat("56", 20)
		nomAmount := coins(5)
		nomFee := new(big.Int).Div(new(big.Int).Mul(nomAmount, big.NewInt(250)), big.NewInt(int64(constants.MaximumFee)))
		wrappedNom := callOK(t, user, bridge, wrap(definition.NoMClass, nomChain, nomDest), znn, nomAmount)
		nomDigest := wrapRequestDigest(t, definition.NoMClass, nomChain, nomContract, wrappedNom.Send.Hash, nomDest, nomTokenAddr, sub(nomAmount, nomFee))
		nomSig := signTssDigest(t, tss2, nomDigest)
		callOK(t, user, bridge, pack(definition.UpdateWrapRequestMethodName, wrappedNom.Send.Hash, nomSig), znn, units(0))
		get(t, &req, "embedded.bridge.getWrapTokenRequestById", wrappedNom.Send.Hash)
		get(t, &fees, "embedded.bridge.getFeeTokenPair", znn)
		if str(req["signature"]) != nomSig || str(fees["accumulatedFee"]) != add(fee, nomFee).String() {
			t.Fatalf("NoM wrap after update: %v, fees %v", req, fees)
		}
	}) {
		return
	}

	t.Run("FB-11_wrap_owned_pair_burns", func(t *testing.T) {
		cover(t, "E1", "contract-method", "bridge.WrapToken")
		cover(t, "E5", "contract-method", "bridge.WrapToken")
		bowTokenAddr := "0x" + strings.Repeat("77", 20)
		issue := definition.ABIToken.PackMethodPanic(definition.IssueMethodName, "BridgeOwned", "BOW"+runTag, "e2e.test", coins(1000), coins(10000), uint8(8), true, true, false)
		callOK(t, user, types.TokenContract, issue, znn, constants.TokenIssueAmount)
		receiveAll(t, user, 1)
		var ownedTokens obj
		get(t, &ownedTokens, "embedded.token.getByOwner", user.Address, 0, 10)
		if len(listOf(ownedTokens)) != 1 {
			t.Fatalf("tokens issued by the bridge user: %v", ownedTokens)
		}
		bowZts = types.ParseZTSPanic(str(listOf(ownedTokens)[0].(obj)["tokenStandard"]))
		// An owned pair's burn and mint descendants are sent by the bridge,
		// so the bridge must own the ZTS (as in createZtsOwnedByBridge in the
		// contract tests). Without this transfer the wrap burn succeeds because
		// BOW is burnable, but the redeem mint is refused for lack of ownership.
		callOK(t, user, types.TokenContract,
			definition.ABIToken.PackMethodPanic(definition.UpdateTokenMethodName, bowZts, bridge, true, true), znn, units(0))
		setPairWait(t, class, chain, bowZts, bowTokenAddr, true, 100, 4)

		// Wrong asset: QSR has no pair on the network and is refunded.
		evmDest := "0xAbCdEf0123456789AbCdEf0123456789AbCdEf01"
		qsrBefore := bal(t, user.Address, qsr)
		callFail(t, user, bridge, pack(definition.WrapTokenMethodName, class, chain, evmDest), qsr, coins(1))
		receiveAll(t, user, 1)
		wantBig(t, "user QSR after the unpaired-token refund", bal(t, user.Address, qsr), qsrBefore)

		var tokBefore obj
		get(t, &tokBefore, "embedded.token.getByZts", bowZts)
		supplyBefore := bigOf(t, tokBefore["totalSupply"])
		amount := coins(50)
		fee := new(big.Int).Div(new(big.Int).Mul(amount, big.NewInt(100)), big.NewInt(int64(constants.MaximumFee)))
		netAmount := sub(amount, fee)
		holderBefore := bal(t, user.Address, bowZts)
		wrapped := callOK(t, user, bridge, pack(definition.WrapTokenMethodName, class, chain, evmDest), bowZts, amount)
		wantBig(t, "holder BOW after the wrap", bal(t, user.Address, bowZts), sub(holderBefore, amount))
		if len(wrapped.Receive.DescendantBlocks) != 1 {
			t.Fatalf("owned wrap made %d descendants, want the burn: %+v", len(wrapped.Receive.DescendantBlocks), wrapped.Receive.DescendantBlocks)
		}
		burn := wrapped.Receive.DescendantBlocks[0]
		if burn.BlockType != nom.BlockTypeContractSend || burn.ToAddress != types.TokenContract || burn.TokenStandard != bowZts ||
			burn.Amount == nil || burn.Amount.Cmp(netAmount) != 0 || !bytes.Equal(burn.Data, definition.ABIToken.PackMethodPanic(definition.BurnMethodName)) {
			t.Fatalf("owned wrap burn block: %+v", burn)
		}
		burned, err := net.WaitAnswer(burn, wait)
		if err != nil || !burned.OK() {
			t.Fatalf("token contract receive of the wrap burn: %+v, %v", burned, err)
		}
		var tokAfter obj
		get(t, &tokAfter, "embedded.token.getByZts", bowZts)
		wantBig(t, "BOW supply after the burn", bigOf(t, tokAfter["totalSupply"]), sub(supplyBefore, netAmount))

		digest := wrapRequestDigest(t, class, chain, contract, wrapped.Send.Hash, evmDest, bowTokenAddr, netAmount)
		callOK(t, stranger, bridge, pack(definition.UpdateWrapRequestMethodName, wrapped.Send.Hash, signTssDigest(t, tss2, digest)), znn, units(0))
	})

	t.Run("FB-12_unwrap_redeem_and_revoke", func(t *testing.T) {
		cover(t, "E1", "contract-method", "bridge.UnwrapToken")
		cover(t, "E3", "contract-method", "bridge.UnwrapToken")
		cover(t, "E4", "contract-method", "bridge.UnwrapToken")
		cover(t, "E6", "contract-method", "bridge.UnwrapToken")
		cover(t, "E1", "contract-method", "bridge.Redeem")
		cover(t, "E4", "contract-method", "bridge.Redeem")
		cover(t, "E5", "contract-method", "bridge.Redeem")
		cover(t, "E1", "contract-method", "bridge.RevokeUnwrapRequest")
		cover(t, "E3", "contract-method", "bridge.RevokeUnwrapRequest")
		cover(t, "E4", "contract-method", "bridge.RevokeUnwrapRequest")
		cover(t, "E1", "rpc-method", "BridgeApi.GetUnwrapTokenRequestByHashAndLog", "BridgeApi.GetAllUnwrapTokenRequests", "BridgeApi.GetAllUnwrapTokenRequestsByToAddress")
		cover(t, "E6", "error", "vm/constants.ErrInvalidECDSASignature")

		const redeemDelay = uint64(8)
		unwrap := func(tx types.Hash, logIndex uint32, to types.Address, tokAddr string, amount *big.Int, sig string) []byte {
			return pack(definition.UnwrapTokenMethodName, class, chain, tx, logIndex, to, tokAddr, amount, sig)
		}
		signUnwrap := func(tx types.Hash, logIndex uint32, to types.Address, amount *big.Int) string {
			return signTssDigest(t, tss2, unwrapRequestDigest(t, class, chain, tx, logIndex, to, tokenAddr, amount))
		}

		// 1) Register and redeem 3 ZNN to the user, triggered by a stranger.
		tx1 := types.NewHash([]byte("bridge e2e unwrap 1 " + runTag))
		amt1 := coins(3)
		digest1 := unwrapRequestDigest(t, class, chain, tx1, 0, user.Address, tokenAddr, amt1)
		if prod, err := implementation.GetUnwrapTokenRequestMessage(&definition.UnwrapTokenParam{
			NetworkClass: class, ChainId: chain, TransactionHash: tx1, LogIndex: 0,
			ToAddress: user.Address, TokenAddress: tokenAddr, Amount: amt1,
		}); err != nil || !bytes.Equal(prod, digest1) {
			t.Fatalf("unwrap digest %x does not match the contract's %x (%v)", digest1, prod, err)
		}
		callReject(t, constants.ErrInvalidECDSASignature.Error(), stranger, bridge,
			unwrap(tx1, 0, user.Address, tokenAddr, amt1, strings.Repeat("B", constants.ECDSASignatureStringMaxLength+1)), znn, units(0))
		callFail(t, stranger, bridge, unwrap(tx1, 0, user.Address, tokenAddr, amt1, signTssDigest(t, tssWrong, digest1)), znn, units(0),
			watchMissing(constants.ErrDataNonExistent.Error(), "embedded.bridge.getUnwrapTokenRequestByHashAndLog", tx1, 0))
		sig1 := signTssDigest(t, tss2, digest1)
		registered := callOK(t, stranger, bridge, unwrap(tx1, 0, user.Address, tokenAddr, amt1, sig1), znn, units(0))
		var req obj
		get(t, &req, "embedded.bridge.getUnwrapTokenRequestByHashAndLog", tx1, 0)
		if str(req["registrationMomentumHeight"]) != fmt.Sprint(registered.Receive.MomentumAcknowledged.Height) ||
			str(req["toAddress"]) != user.Address.String() || str(req["amount"]) != amt1.String() ||
			str(req["signature"]) != sig1 || str(req["redeemed"]) != "0" || str(req["revoked"]) != "0" {
			t.Fatalf("unwrap request read back: %v", req)
		}
		// While redeemableIn counts down it changes with every momentum, so
		// these two refusals are checked against the stored fields rather than
		// the raw getter answer.
		callFail(t, stranger, bridge, unwrap(tx1, 0, user.Address, tokenAddr, amt1, sig1), znn, units(0)) // duplicate (txHash, logIndex)

		redeem := func(tx types.Hash, logIndex uint32) []byte {
			return pack(definition.RedeemUnwrapMethodName, tx, logIndex)
		}
		regHeight := registered.Receive.MomentumAcknowledged.Height
		early := callFail(t, stranger, bridge, redeem(tx1, 0), znn, units(0)) // inside RedeemDelay
		earlyHeight := early.Receive.MomentumAcknowledged.Height
		if earlyHeight >= regHeight+redeemDelay {
			t.Fatalf("the early Redeem executed at height %d, not inside the delay from %d", earlyHeight, regHeight)
		}
		get(t, &req, "embedded.bridge.getUnwrapTokenRequestByHashAndLog", tx1, 0)
		if str(req["registrationMomentumHeight"]) != fmt.Sprint(regHeight) || str(req["signature"]) != sig1 ||
			str(req["redeemed"]) != "0" || str(req["revoked"]) != "0" {
			t.Fatalf("unwrap request changed by the refused duplicate or early redeem: %v", req)
		}
		if err := net.WaitHeight(regHeight+redeemDelay, 5*time.Minute); err != nil {
			t.Fatal(err)
		}
		userBefore := bal(t, user.Address, znn)
		bridgeBefore := bal(t, bridge, znn)
		net.Expect(user.Address, bridge, znn, amt1, redeem(tx1, 0), "redeem-locked-1", nil)
		accepted := callOK(t, stranger, bridge, redeem(tx1, 0), znn, units(0))
		acceptedHeight := accepted.Receive.MomentumAcknowledged.Height
		// A pass still proves an ordinary early refusal and later redeem. Claim
		// boundary coverage only if the receipts hit both exact heights.
		if earlyHeight == regHeight+redeemDelay-1 && acceptedHeight == regHeight+redeemDelay {
			cover(t, "E12", "contract-method", "bridge.Redeem")
		}
		receiveAll(t, user, 1)
		wantBig(t, "user ZNN after the redeem", bal(t, user.Address, znn), add(userBefore, amt1))
		wantBig(t, "bridge ZNN after the redeem", bal(t, bridge, znn), sub(bridgeBefore, amt1))
		get(t, &req, "embedded.bridge.getUnwrapTokenRequestByHashAndLog", tx1, 0)
		if str(req["redeemed"]) != "1" {
			t.Fatalf("unwrap request after redeem: %v", req)
		}
		callFail(t, stranger, bridge, redeem(tx1, 0), znn, units(0),
			watch("embedded.bridge.getUnwrapTokenRequestByHashAndLog", tx1, 0)) // already redeemed

		// 2) The administrator revokes a second request; it can never be redeemed.
		tx2 := types.NewHash([]byte("bridge e2e unwrap 2 " + runTag))
		amt2 := coins(2)
		registered2 := callOK(t, stranger, bridge, unwrap(tx2, 1, user.Address, tokenAddr, amt2, signUnwrap(tx2, 1, user.Address, amt2)), znn, units(0))
		revoke := pack(definition.RevokeUnwrapRequestMethodName, tx2, uint32(1))
		callFail(t, stranger, bridge, revoke, znn, units(0))
		callOK(t, admin, bridge, revoke, znn, units(0))
		get(t, &req, "embedded.bridge.getUnwrapTokenRequestByHashAndLog", tx2, 1)
		if str(req["revoked"]) != "1" {
			t.Fatalf("unwrap request after revoke: %v", req)
		}
		if err := net.WaitHeight(registered2.Receive.MomentumAcknowledged.Height+redeemDelay, 5*time.Minute); err != nil {
			t.Fatal(err)
		}
		callFail(t, stranger, bridge, redeem(tx2, 1), znn, units(0),
			watch("embedded.bridge.getUnwrapTokenRequestByHashAndLog", tx2, 1))
		wantBig(t, "bridge ZNN after the revoked redeem", bal(t, bridge, znn), sub(bridgeBefore, amt1))

		// 3) A request larger than the bridge's locked balance cannot be paid out.
		overdrawnTx := types.NewHash([]byte("bridge e2e unwrap 3 " + runTag))
		tooMuch := coins(50)
		callOK(t, stranger, bridge, unwrap(overdrawnTx, 0, user.Address, tokenAddr, tooMuch, signUnwrap(overdrawnTx, 0, user.Address, tooMuch)), znn, units(0))
		get(t, &req, "embedded.bridge.getUnwrapTokenRequestByHashAndLog", overdrawnTx, 0)
		if err := net.WaitHeight(bigOf(t, req["registrationMomentumHeight"]).Uint64()+redeemDelay, 5*time.Minute); err != nil {
			t.Fatal(err)
		}
		callFail(t, stranger, bridge, redeem(overdrawnTx, 0), znn, units(0),
			watch("embedded.bridge.getUnwrapTokenRequestByHashAndLog", overdrawnTx, 0))

		// Leave a mature, unrevoked and affordable request for FB-14. It must be
		// refused only because the bridge is halted, then paid after the unhalt window.
		payableTx = types.NewHash([]byte("bridge e2e unwrap payable " + runTag))
		payableAmount := coins(1)
		payable := callOK(t, stranger, bridge, unwrap(payableTx, 0, user.Address, tokenAddr, payableAmount, signUnwrap(payableTx, 0, user.Address, payableAmount)), znn, units(0))
		if err := net.WaitHeight(payable.Receive.MomentumAcknowledged.Height+redeemDelay, 5*time.Minute); err != nil {
			t.Fatal(err)
		}
		get(t, &req, "embedded.bridge.getUnwrapTokenRequestByHashAndLog", payableTx, 0)
		if str(req["amount"]) != payableAmount.String() || str(req["redeemed"]) != "0" || str(req["revoked"]) != "0" || str(req["redeemableIn"]) != "0" {
			t.Fatalf("unwrap request saved for the halted redeem is not mature and payable: %v", req)
		}

		var mine, all obj
		get(t, &mine, "embedded.bridge.getAllUnwrapTokenRequestsByToAddress", user.Address.String(), 0, 10)
		get(t, &all, "embedded.bridge.getAllUnwrapTokenRequests", 0, 10)
		want := map[string]bool{
			tx1.String() + "/0": true, tx2.String() + "/1": true,
			overdrawnTx.String() + "/0": true, payableTx.String() + "/0": true,
		}
		for _, tc := range []struct {
			name string
			page obj
		}{{"by address", mine}, {"all", all}} {
			rows := listOf(tc.page)
			if str(tc.page["count"]) != fmt.Sprint(len(want)) || len(rows) != len(want) {
				t.Fatalf("unwrap request list %s: %v", tc.name, tc.page)
			}
			seen := map[string]bool{}
			for _, entry := range rows {
				row, ok := entry.(obj)
				if !ok {
					t.Fatalf("unwrap request list %s has a non-object row: %v", tc.name, entry)
				}
				key := str(row["transactionHash"]) + "/" + str(row["logIndex"])
				if !want[key] || seen[key] {
					t.Fatalf("unwrap request list %s returned unexpected or duplicate (transactionHash, logIndex) %s: %v", tc.name, key, rows)
				}
				seen[key] = true
			}
		}
	})

	t.Run("FB-13_unwrap_and_redeem_owned_pair_mints", func(t *testing.T) {
		cover(t, "E1", "contract-method", "bridge.UnwrapToken")
		cover(t, "E1", "contract-method", "bridge.Redeem")
		if bowZts == types.ZeroTokenStandard {
			t.Fatal("FB-11 did not issue the owned token")
		}
		bowTokenAddr := "0x" + strings.Repeat("77", 20)
		bowTx := types.NewHash([]byte("bridge e2e unwrap owned " + runTag))
		amount := coins(7)
		digest := unwrapRequestDigest(t, class, chain, bowTx, 0, user.Address, bowTokenAddr, amount)
		sig := signTssDigest(t, tss2, digest)
		registered := callOK(t, user, bridge,
			pack(definition.UnwrapTokenMethodName, class, chain, bowTx, uint32(0), user.Address, bowTokenAddr, amount, sig), znn, units(0))
		if err := net.WaitHeight(registered.Receive.MomentumAcknowledged.Height+4, 5*time.Minute); err != nil {
			t.Fatal(err)
		}
		var tokBefore obj
		get(t, &tokBefore, "embedded.token.getByZts", bowZts)
		supplyBefore := bigOf(t, tokBefore["totalSupply"])
		holderBefore := bal(t, user.Address, bowZts)

		redeem := pack(definition.RedeemUnwrapMethodName, bowTx, uint32(0))
		mintData := definition.ABIToken.PackMethodPanic(definition.MintMethodName, bowZts, amount, user.Address)
		// The TokenContract -> user mint payout carries no calldata. Its
		// immediate producing call is Mint on the Bridge -> TokenContract
		// descendant, not the outer Redeem call: the driver attributes a
		// second-hop payment to the receive that directly made it.
		net.Expect(user.Address, types.TokenContract, bowZts, amount, mintData, "redeem-owned", nil)
		res := callOK(t, stranger, bridge, redeem, znn, units(0))
		if len(res.Receive.DescendantBlocks) != 1 {
			t.Fatalf("owned redeem made %d descendants, want the mint: %+v", len(res.Receive.DescendantBlocks), res.Receive.DescendantBlocks)
		}
		if hop := res.Receive.DescendantBlocks[0]; hop.ToAddress != types.TokenContract || hop.Amount == nil || hop.Amount.Sign() != 0 || !bytes.Equal(hop.Data, mintData) {
			t.Fatalf("owned redeem mint hop: %+v, want Mint calldata %x", hop, mintData)
		}
		minted, err := net.WaitAnswer(res.Receive.DescendantBlocks[0], wait)
		if err != nil || !minted.OK() {
			t.Fatalf("token contract receive of the redeem mint: %+v, %v", minted, err)
		}
		receiveAll(t, user, 1)
		wantBig(t, "user BOW after the mint", bal(t, user.Address, bowZts), add(holderBefore, amount))
		var tokAfter obj
		get(t, &tokAfter, "embedded.token.getByZts", bowZts)
		wantBig(t, "BOW supply after the mint", bigOf(t, tokAfter["totalSupply"]), add(supplyBefore, amount))
	})

	t.Run("FB-14_tss_signed_halt_and_unhalt_window", func(t *testing.T) {
		cover(t, "E1", "contract-method", "bridge.Halt")
		cover(t, "E3", "contract-method", "bridge.Halt")
		cover(t, "E4", "contract-method", "bridge.Halt")
		cover(t, "E4", "contract-method", "bridge.WrapToken")
		cover(t, "E4", "contract-method", "bridge.Redeem")
		cover(t, "E12", "contract-method", "bridge.Unhalt")
		halt := func(sig string) []byte { return pack(definition.HaltMethodName, sig) }
		digest := haltDigest(t, 1)
		if prod, err := implementation.GetBasicMethodMessage(definition.HaltMethodName, 1, definition.NoMClass, uint64(net.ChainID)); err != nil || !bytes.Equal(prod, digest) {
			t.Fatalf("halt digest %x does not match the contract's %x (%v)", digest, prod, err)
		}
		callFail(t, stranger, bridge, halt(signTssDigest(t, tss1, digest)), znn, units(0), watch("embedded.bridge.getBridgeInfo"))
		callOK(t, stranger, bridge, halt(signTssDigest(t, tss2, digest)), znn, units(0))
		var info obj
		get(t, &info, "embedded.bridge.getBridgeInfo")
		if str(info["halted"]) != "true" || str(info["tssNonce"]) != "2" {
			t.Fatalf("bridge info after the TSS-signed halt: %v", info)
		}
		callFail(t, stranger, bridge, halt(signTssDigest(t, tss2, digest)), znn, units(0), watch("embedded.bridge.getBridgeInfo")) // already halted

		evmDest := "0xAbCdEf0123456789AbCdEf0123456789AbCdEf01"
		wrap := pack(definition.WrapTokenMethodName, class, chain, evmDest)
		callFail(t, user, bridge, wrap, znn, coins(1)) // halted, refunded
		receiveAll(t, user, 1)
		callFail(t, stranger, bridge, pack(definition.RedeemUnwrapMethodName, payableTx, uint32(0)), znn, units(0),
			watch("embedded.bridge.getUnwrapTokenRequestByHashAndLog", payableTx, 0))

		unhaltRes := callOK(t, admin, bridge, pack(definition.UnhaltMethodName), znn, units(0))
		get(t, &info, "embedded.bridge.getBridgeInfo")
		unhaltedAt := bigOf(t, info["unhaltedAt"]).Uint64()
		window := bigOf(t, info["unhaltDurationInMomentums"]).Uint64()
		if str(info["halted"]) != "false" || window != constants.MinUnhaltDurationInMomentums || unhaltedAt != unhaltRes.Receive.MomentumAcknowledged.Height {
			t.Fatalf("bridge info after unhalt: %v (unhalt receive acknowledged height %d)", info, unhaltRes.Receive.MomentumAcknowledged.Height)
		}
		// CheckBridgeHalted refuses while UnhaltedAt + window >= frontier
		// height. Publish around that edge and judge each call by the
		// momentum height it executes on, then receive every refund owed.
		edge := unhaltedAt + window
		beforeWraps := bal(t, user.Address, znn)
		var sent []*nom.AccountBlock
		for at := edge - 2; at <= edge; at++ {
			if err := net.WaitHeight(at, 10*time.Minute); err != nil {
				t.Fatal(err)
			}
			blk, err := net.Send(user, &nom.AccountBlock{BlockType: nom.BlockTypeUserSend, ToAddress: bridge, Data: wrap, TokenStandard: znn, Amount: coins(1)}, nil)
			if err != nil {
				t.Fatal(err)
			}
			sent = append(sent, blk)
		}
		atEdge, afterEdge, opened := false, false, false
		refunds, locked := 0, 0
		var seen []string
		for _, blk := range sent {
			r, err := net.WaitContract(blk.Hash, wait)
			if err != nil {
				t.Fatal(err)
			}
			h := r.Receive.MomentumAcknowledged.Height
			seen = append(seen, fmt.Sprintf("%d:%d", h, r.Status))
			switch {
			case h <= edge && r.Status != StatusFail:
				t.Fatalf("WrapToken executed at height %d inside the unhalt window from %d succeeded", h, unhaltedAt)
			case h <= edge:
				mustFail(t, r, nil)
				atEdge = atEdge || h == edge
				refunds++
			case r.Status != StatusSuccess:
				t.Fatalf("WrapToken executed at height %d after the unhalt window from %d failed", h, unhaltedAt)
			case opened:
				locked++
			default:
				opened = true
				afterEdge = h == edge+1
				locked++
			}
		}
		receiveAll(t, user, refunds)
		wantBig(t, "user ZNN after the unhalt-window refunds and wraps", bal(t, user.Address, znn),
			sub(beforeWraps, new(big.Int).Mul(big.NewInt(int64(locked)), coins(1))))
		if !atEdge || !afterEdge {
			t.Fatalf("inconclusive, run the group again: no WrapToken executed exactly on height %d and %d (height:status %v)", edge, edge+1, seen)
		}

		// The request refused by the halt was otherwise payable: redeem that same
		// request now that a post-window wrap has succeeded.
		var payableRequest obj
		get(t, &payableRequest, "embedded.bridge.getUnwrapTokenRequestByHashAndLog", payableTx, 0)
		if str(payableRequest["redeemed"]) != "0" || str(payableRequest["revoked"]) != "0" || str(payableRequest["redeemableIn"]) != "0" {
			t.Fatalf("halted redeem fixture after the unhalt window: %v", payableRequest)
		}
		amount := bigOf(t, payableRequest["amount"])
		redeemData := pack(definition.RedeemUnwrapMethodName, payableTx, uint32(0))
		userBefore, bridgeBefore := bal(t, user.Address, znn), bal(t, bridge, znn)
		net.Expect(user.Address, bridge, znn, amount, redeemData, "redeem-after-unhalt", nil)
		callOK(t, stranger, bridge, redeemData, znn, units(0))
		receiveAll(t, user, 1)
		wantBig(t, "user ZNN after redeeming the halted fixture", bal(t, user.Address, znn), add(userBefore, amount))
		wantBig(t, "bridge ZNN after redeeming the halted fixture", bal(t, bridge, znn), sub(bridgeBefore, amount))
		get(t, &payableRequest, "embedded.bridge.getUnwrapTokenRequestByHashAndLog", payableTx, 0)
		if str(payableRequest["redeemed"]) != "1" {
			t.Fatalf("halted redeem fixture was not redeemed after the unhalt window: %v", payableRequest)
		}
	})

	t.Run("FB-15_emergency_and_guardian_recovery", func(t *testing.T) {
		cover(t, "E1", "contract-method", "bridge.Emergency")
		cover(t, "E3", "contract-method", "bridge.Emergency")
		cover(t, "E1", "contract-method", "bridge.ProposeAdministrator")
		cover(t, "E2", "contract-method", "bridge.ProposeAdministrator")
		cover(t, "E3", "contract-method", "bridge.ProposeAdministrator")
		cover(t, "E4", "contract-method", "bridge.ProposeAdministrator")
		cover(t, "E4", "contract-method", "bridge.WrapToken")
		cover(t, "E1", "contract-method", "bridge.ChangeTssECDSAPubKey")
		cover(t, "E1", "contract-method", "bridge.Unhalt")
		cover(t, "E2", "error", "vm/constants.ErrForbiddenParam")

		emergency := pack(definition.EmergencyMethodName)
		callFail(t, stranger, bridge, emergency, znn, units(0), watch("embedded.bridge.getBridgeInfo"))
		callOK(t, admin, bridge, emergency, znn, units(0))
		var info obj
		get(t, &info, "embedded.bridge.getBridgeInfo")
		if str(info["administrator"]) != types.ZeroAddress.String() || str(info["compressedTssECDSAPubKey"]) != "" ||
			str(info["decompressedTssECDSAPubKey"]) != "" || str(info["halted"]) != "true" {
			t.Fatalf("bridge info after Emergency: %v", info)
		}
		evmDest := "0xAbCdEf0123456789AbCdEf0123456789AbCdEf01"
		wrap := pack(definition.WrapTokenMethodName, class, chain, evmDest)
		callFail(t, user, bridge, wrap, znn, coins(1)) // uninitialized bridge
		receiveAll(t, user, 1)

		propose := func(to types.Address) []byte { return pack(definition.ProposeAdministratorMethodName, to) }
		callReject(t, constants.ErrForbiddenParam.Error(), guardians[0], bridge, propose(types.ZeroAddress), znn, units(0))
		callFail(t, stranger, bridge, propose(stranger.Address), znn, units(0), watch("embedded.bridge.getSecurityInfo"))
		callFail(t, admin, bridge, propose(admin.Address), znn, units(0), watch("embedded.bridge.getSecurityInfo")) // old admin is not a guardian

		newAdmin := newAccount(t, 129, 0, 0, 1500)
		for i := 0; i < 2; i++ {
			callOK(t, guardians[i], bridge, propose(newAdmin.Address), znn, units(0))
			get(t, &info, "embedded.bridge.getBridgeInfo")
			if str(info["administrator"]) != types.ZeroAddress.String() {
				t.Fatalf("%d of %d guardian votes elected an administrator without a majority", i+1, len(guardians))
			}
		}
		callOK(t, guardians[2], bridge, propose(newAdmin.Address), znn, units(0))
		get(t, &info, "embedded.bridge.getBridgeInfo")
		if str(info["administrator"]) != newAdmin.Address.String() {
			t.Fatalf("administrator after 3 of 5 guardian votes: %v", info)
		}
		var sec obj
		get(t, &sec, "embedded.bridge.getSecurityInfo")
		if votes, _ := sec["guardiansVotes"].([]interface{}); len(votes) != len(guardians) {
			t.Fatalf("guardian votes after the election: %v", sec)
		} else {
			for _, vote := range votes {
				if str(vote) != types.ZeroAddress.String() {
					t.Errorf("guardian vote not reset after the election: %v", votes)
					break
				}
			}
		}
		callFail(t, guardians[3], bridge, propose(stranger.Address), znn, units(0), watch("embedded.bridge.getBridgeInfo")) // no longer in emergency

		// The elected administrator lifts the halt and restores the TSS key.
		callOK(t, newAdmin, bridge, pack(definition.UnhaltMethodName), znn, units(0))
		get(t, &info, "embedded.bridge.getBridgeInfo")
		if err := net.WaitHeight(bigOf(t, info["unhaltedAt"]).Uint64()+bigOf(t, info["unhaltDurationInMomentums"]).Uint64()+1, 5*time.Minute); err != nil {
			t.Fatal(err)
		}
		p3 := compressedTssPub(tss3)
		restore := pack(definition.ChangeTssECDSAPubKeyMethodName, p3, "", "")
		opened := callOK(t, newAdmin, bridge, restore, znn, units(0))
		if err := net.WaitHeight(opened.Receive.MomentumAcknowledged.Height+constants.MinSoftDelay+1, 5*time.Minute); err != nil {
			t.Fatal(err)
		}
		callOK(t, newAdmin, bridge, restore, znn, units(0))
		get(t, &info, "embedded.bridge.getBridgeInfo")
		if str(info["administrator"]) != newAdmin.Address.String() || str(info["compressedTssECDSAPubKey"]) != p3 ||
			str(info["decompressedTssECDSAPubKey"]) != decompressedTssPub(tss3) {
			t.Fatalf("bridge info after the guardian recovery: %v", info)
		}

		// Token movements work again under the recovered key.
		amount := coins(1)
		fee := new(big.Int).Div(new(big.Int).Mul(amount, big.NewInt(250)), big.NewInt(int64(constants.MaximumFee)))
		wrapped := callOK(t, user, bridge, wrap, znn, amount)
		digest := wrapRequestDigest(t, class, chain, contract, wrapped.Send.Hash, evmDest, tokenAddr, sub(amount, fee))
		sig := signTssDigest(t, tss3, digest)
		callOK(t, user, bridge, pack(definition.UpdateWrapRequestMethodName, wrapped.Send.Hash, sig), znn, units(0))
		var req obj
		get(t, &req, "embedded.bridge.getWrapTokenRequestById", wrapped.Send.Hash)
		if str(req["signature"]) != sig {
			t.Fatalf("wrap request after the guardian recovery: %v", req)
		}
	})
}

// pairAsSet says how a token pair differs from the one FB-3 sets, field by
// field and type by type, or "" if it does not. Only the token address, a
// hex string, is compared without regard to case.
func pairAsSet(v interface{}, tokenAddr string) string {
	pair, ok := v.(obj)
	if !ok {
		return fmt.Sprintf("not a pair: %v", v)
	}
	want := map[string]interface{}{
		"tokenStandard": znn.String(), "bridgeable": true, "redeemable": true, "owned": false,
		"minAmount": "1", "feePercentage": float64(constants.MaximumFee), "redeemDelay": float64(2), "metadata": "{}",
	}
	if len(pair) != len(want)+1 {
		return fmt.Sprintf("%d members, want %d: %v", len(pair), len(want)+1, pair)
	}
	for field, w := range want {
		if got, ok := pair[field]; !ok || got != w {
			return fmt.Sprintf("field %s reads %#v (present: %v), want %#v", field, got, ok, w)
		}
	}
	if a, ok := pair["tokenAddress"].(string); !ok || !strings.EqualFold(a, tokenAddr) {
		return fmt.Sprintf("field tokenAddress reads %#v, want %s", pair["tokenAddress"], tokenAddr)
	}
	return ""
}

// stakeRecord is a stake as the stake contract holds it.
type stakeRecord struct {
	start, revoke int64 // unix seconds; revoke 0 while not cancelled
	weight        *big.Int
}

// weightIn is the stake's weight within [from, to): its weighted amount
// times the seconds it was active then, as getWeightedStake computes it.
func (r stakeRecord) weightIn(from, to int64) *big.Int {
	if r.start > from {
		from = r.start
	}
	if r.revoke != 0 && r.revoke < to {
		to = r.revoke
	}
	if from >= to {
		return new(big.Int)
	}
	return new(big.Int).Mul(big.NewInt(to-from), r.weight)
}

// ackTime is the timestamp of the momentum a contract receive acknowledges:
// the frontier momentum the contract executed against.
func ackTime(t *testing.T, res *Result) int64 {
	t.Helper()
	return momentumTime(t, res.Receive.MomentumAcknowledged.Height, res.Receive.MomentumAcknowledged.Hash)
}

// momentumTime is the timestamp of the momentum at that height, which must
// have that hash.
func momentumTime(t *testing.T, height uint64, hash types.Hash) int64 {
	t.Helper()
	var page struct {
		List []struct {
			Height    uint64     `json:"height"`
			Hash      types.Hash `json:"hash"`
			Timestamp int64      `json:"timestamp"`
		} `json:"list"`
	}
	get(t, &page, "ledger.getMomentumsByHeight", height, 1)
	if len(page.List) != 1 || page.List[0].Height != height || page.List[0].Hash != hash || page.List[0].Timestamp == 0 {
		t.Fatalf("momentum %s at height %d reads as %+v", hash, height, page.List)
	}
	return page.List[0].Timestamp
}

// genesisTime is the genesis momentum's timestamp, where epoch 0 starts.
func genesisTime(t *testing.T) int64 {
	t.Helper()
	var page struct {
		List []struct {
			Height    uint64 `json:"height"`
			Timestamp int64  `json:"timestamp"`
		} `json:"list"`
	}
	get(t, &page, "ledger.getMomentumsByHeight", 1, 1)
	if len(page.List) != 1 || page.List[0].Height != 1 || page.List[0].Timestamp == 0 {
		t.Fatalf("genesis momentum: %+v", page.List)
	}
	return page.List[0].Timestamp
}

// weighted is the weighted amount of a stake: amount times
// (9 + duration in stake time units) / 10, as getWeightedStakeAmount
// computes it.
func weighted(amount *big.Int, seconds int64) *big.Int {
	w := new(big.Int).Mul(amount, big.NewInt(9+seconds/constants.StakeTimeUnitSec))
	return w.Quo(w, big.NewInt(10))
}

// acceleratorUpdate sends one accelerator Update call from caller and
// reports whether it executed, with the acknowledged height of the latest
// update the contract has executed as of the receipt: the driver's own if it
// executed, else the last one before it, a pillar's or the driver's (0 if
// none). The contract refusing the call for being too soon is expected; any
// other error, a refusal at publish or a receipt the endpoints disagree on,
// fails the case.
func acceleratorUpdate(t *testing.T, caller *wallet.KeyPair) (bool, uint64) {
	t.Helper()
	az := types.AcceleratorContract
	res, err := call(caller, az, definition.ABIAccelerator.PackMethodPanic(definition.UpdateMethodName), znn, units(0))
	if err != nil {
		t.Fatalf("the driver's update call: %v", err)
	}
	// Executed or refused, the outcome must be what CanPerformUpdate
	// decides from the last update that executed before this receipt on
	// its own chain: due once UpdateMinNumMomentums momentums separate
	// their acknowledged heights. A refusal is a VM receive failure.
	last := lastUpdateBefore(t, az, res.Receive)
	at := res.Receive.MomentumAcknowledged.Height
	due := last+constants.UpdateMinNumMomentums <= at
	if !res.OK() && due {
		t.Fatalf("the accelerator refused an update at momentum %d; the last executed update was at %d, so it was due", at, last)
	}
	if res.OK() && !due {
		t.Fatalf("the accelerator executed an update at momentum %d; the last executed update was at %d, so it was too soon", at, last)
	}
	if res.OK() {
		return true, at
	}
	return false, last
}

// updateExecutedAbove sends accelerator Update calls from caller until an
// update, the driver's or a pillar's, has executed with an acknowledged
// momentum above height, and returns that momentum's height. An update
// reads the active pillars at the momentum it acknowledges, so one above
// the frontier read after a pillar change sees the change.
func updateExecutedAbove(t *testing.T, caller *wallet.KeyPair, height uint64) uint64 {
	t.Helper()
	var at uint64
	eventually(t, 3*time.Minute, fmt.Sprintf("an accelerator update executes above momentum %d", height), func() bool {
		_, at = acceleratorUpdate(t, caller)
		return at > height
	})
	return at
}

// frontierHeight is the height of the rpc endpoint's frontier momentum.
func frontierHeight(t *testing.T) uint64 {
	t.Helper()
	m, err := net.Frontier()
	if err != nil {
		t.Fatalf("frontier: %v", err)
	}
	return m.Height
}

// lastUpdateBefore is the momentum height the last update the contract
// executed before the receipt acknowledged, or 0 if none: what the contract
// keeps as its last update height. It walks back from the receipt by the
// previous-block hashes, so the history read is the one the receipt was
// built on: each block must be the contract's, at the height below the last,
// read by its hash. An update is a receive of a send to the contract whose
// data is exactly the Update call, with status success.
func lastUpdateBefore(t *testing.T, contract types.Address, receipt *api.AccountBlock) uint64 {
	t.Helper()
	update := definition.ABICommon.PackMethodPanic(definition.UpdateMethodName)
	if receipt == nil || receipt.Address != contract {
		t.Fatalf("the update receipt %+v is not a block of %s", receipt, contract)
	}
	prev, height := receipt.PreviousHash, receipt.Height
	for height > 1 {
		b, err := net.Block(0, prev)
		if err != nil || b == nil {
			t.Fatalf("block %s, below height %d of %s: %v", prev, height, contract, err)
		}
		if b.Hash != prev || b.Address != contract || b.Height != height-1 {
			t.Fatalf("block %s below height %d of %s reads as %s, block %d of %s", prev, height, contract, b.Hash, b.Height, b.Address)
		}
		prev, height = b.PreviousHash, b.Height
		if b.BlockType != nom.BlockTypeContractReceive || receiveStatus(b) != StatusSuccess {
			continue
		}
		call, err := net.Block(0, b.FromBlockHash)
		if err != nil || call == nil || call.Hash != b.FromBlockHash {
			t.Fatalf("the call %s answered by block %d of %s: %v", b.FromBlockHash, b.Height, contract, err)
		}
		if call.ToAddress != contract || !nom.IsSendBlock(call.BlockType) {
			t.Fatalf("block %d of %s answers %s, a block of type %d to %s", b.Height, contract, call.Hash, call.BlockType, call.ToAddress)
		}
		if bytes.Equal(call.Data, update) {
			return b.MomentumAcknowledged.Height
		}
	}
	if height == 1 && prev != (types.Hash{}) {
		t.Fatalf("the first block of %s names a previous block %s", contract, prev)
	}
	return 0
}

// listOfKey is the list under key, or nil if it is missing or not a list.
func listOfKey(v obj, key string) []interface{} {
	list, _ := v[key].([]interface{})
	return list
}

// bridgeTssKey derives a deterministic secp256k1 key for the simulated
// orchestrator. It is used only on a throwaway devnet and locks nothing else.
func bridgeTssKey(t *testing.T, label string) *ecdsa.PrivateKey {
	t.Helper()
	seed := sha256.Sum256([]byte("e2e bridge tss " + label))
	key, err := gethcrypto.ToECDSA(seed[:])
	if err != nil {
		t.Fatalf("tss key %s: %v", label, err)
	}
	return key
}

func compressedTssPub(key *ecdsa.PrivateKey) string {
	return base64.StdEncoding.EncodeToString(gethcrypto.CompressPubkey(&key.PublicKey))
}

func decompressedTssPub(key *ecdsa.PrivateKey) string {
	return base64.StdEncoding.EncodeToString(gethcrypto.FromECDSAPub(&key.PublicKey))
}

// signTssDigest returns the 65-byte recoverable signature (r || s || v with
// v in {0, 1}) that CheckECDSASignature recovers, base64-encoded.
func signTssDigest(t *testing.T, key *ecdsa.PrivateKey, digest []byte) string {
	t.Helper()
	sig, err := secp256k1.Sign(digest, gethcrypto.FromECDSA(key))
	if err != nil {
		t.Fatalf("sign bridge digest: %v", err)
	}
	return base64.StdEncoding.EncodeToString(sig)
}

func u256(v uint64) *big.Int { return new(big.Int).SetUint64(v) }

// evmPersonalDigest packs args the way an EVM network does and wraps the
// Keccak256 in the "\x19Ethereum Signed Message:\n32" personal-sign envelope.
func evmPersonalDigest(t *testing.T, args eabi.Arguments, values ...interface{}) []byte {
	t.Helper()
	packed, err := args.Pack(values...)
	if err != nil {
		t.Fatalf("pack EVM bridge message: %v", err)
	}
	inner := gethcrypto.Keccak256(packed)
	return gethcrypto.Keccak256([]byte(fmt.Sprintf("\x19Ethereum Signed Message:\n32%s", inner)))
}

// noMMessageDigest packs args and hashes them with SHA3-256 (NoM class).
func noMMessageDigest(t *testing.T, args eabi.Arguments, values ...interface{}) []byte {
	t.Helper()
	packed, err := args.Pack(values...)
	if err != nil {
		t.Fatalf("pack NoM bridge message: %v", err)
	}
	return zcrypto.Hash(packed)
}

// wrapRequestDigest builds the digest the TSS signs for a wrap request from
// the request's own fields, independently of the contract's storage.
func wrapRequestDigest(t *testing.T, class, chain uint32, contract string, id types.Hash, to, token string, netAmount *big.Int) []byte {
	t.Helper()
	args := eabi.Arguments{{Type: definition.Uint256Ty}, {Type: definition.Uint256Ty}, {Type: definition.AddressTy}, {Type: definition.Uint256Ty}, {Type: definition.AddressTy}, {Type: definition.AddressTy}, {Type: definition.Uint256Ty}}
	vals := []interface{}{u256(uint64(class)), u256(uint64(chain)), ecommon.HexToAddress(contract), new(big.Int).SetBytes(id.Bytes()), ecommon.HexToAddress(to), ecommon.HexToAddress(token), netAmount}
	if class == definition.EvmClass {
		return evmPersonalDigest(t, args, vals...)
	}
	return noMMessageDigest(t, args, vals...)
}

// unwrapRequestDigest builds the digest the TSS signs to authorize an unwrap.
func unwrapRequestDigest(t *testing.T, class, chain uint32, tx types.Hash, logIndex uint32, to types.Address, token string, amount *big.Int) []byte {
	t.Helper()
	args := eabi.Arguments{{Type: definition.Uint256Ty}, {Type: definition.Uint256Ty}, {Type: definition.Uint256Ty}, {Type: definition.Uint256Ty}, {Type: definition.Uint256Ty}, {Type: definition.AddressTy}, {Type: definition.Uint256Ty}}
	vals := []interface{}{u256(uint64(class)), u256(uint64(chain)), new(big.Int).SetBytes(tx.Bytes()), u256(uint64(logIndex)), new(big.Int).SetBytes(to.Bytes()), ecommon.HexToAddress(token), amount}
	if class == definition.EvmClass {
		return evmPersonalDigest(t, args, vals...)
	}
	return noMMessageDigest(t, args, vals...)
}

// changeTssKeyDigest is the SHA3-256 digest both the old and the new key sign
// for a non-administrator key rotation.
func changeTssKeyDigest(t *testing.T, nonce uint64, compressedPub string) []byte {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(compressedPub)
	if err != nil || len(raw) != constants.CompressedECDSAPubKeyLength {
		t.Fatalf("compressed TSS key %q: %x (%v)", compressedPub, raw, err)
	}
	args := eabi.Arguments{{Type: definition.StringTy}, {Type: definition.Uint256Ty}, {Type: definition.Uint256Ty}, {Type: definition.Uint256Ty}, {Type: definition.Uint256Ty}}
	return noMMessageDigest(t, args, definition.ChangeTssECDSAPubKeyMethodName, u256(uint64(definition.NoMClass)), u256(uint64(net.ChainID)), u256(nonce), new(big.Int).SetBytes(raw[1:]))
}

// haltDigest is the NoM-class digest a non-administrator signs to halt.
func haltDigest(t *testing.T, nonce uint64) []byte {
	t.Helper()
	args := eabi.Arguments{{Type: definition.StringTy}, {Type: definition.Uint256Ty}, {Type: definition.Uint256Ty}, {Type: definition.Uint256Ty}}
	return noMMessageDigest(t, args, definition.HaltMethodName, u256(uint64(definition.NoMClass)), u256(uint64(net.ChainID)), u256(nonce))
}
