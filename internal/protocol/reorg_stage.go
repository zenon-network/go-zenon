package protocol

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/zenon-network/go-zenon-v1/internal/nom"
	"github.com/zenon-network/go-zenon-v1/internal/p2p"
	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// ReorgStageMemBytes bounds how many bytes of a staged reorg candidate a sync
// session keeps in RAM. Blocks beyond it spill to a temporary file (LUP-185).
const ReorgStageMemBytes = 8 * 1024 * 1024

// maxStagedReorgBlocks bounds a staged reorg candidate. A side chain may roll
// back at most MaxSideChainRollback canonical blocks, so it surpasses the
// local frontier after at most one more block.
const maxStagedReorgBlocks = int(MaxSideChainRollback) + 1

// reorgStageFilePattern names the temporary files reorg candidates spill to.
const reorgStageFilePattern = "zenon-reorg-stage-*.rlp"

// readyBlock is a block taken from the block cache for import.
type readyBlock struct {
	hash types.Hash
	// height is the height the session origin's header chain queued hash at.
	height uint64
	dm     *nom.DetailedMomentum
	bytes  int64 // block cache size estimate
	// deliverer is the peer that delivered dm in reply to a request for hash
	// (cachedBlock.origin). An import failure of dm that its hash does not
	// decide is held against this peer, not the session origin (LUP-184). A
	// block retained across an import deferral goes back into the block cache
	// under the same peer (LUP-193).
	deliverer p2p.NodeID
}

// stagedBlock is a readyBlock held by a reorgStage. Spilling moves only dm to
// the stage file: hash, height, bytes and deliverer stay in RAM, so a block
// read back by take is still attributed to the peer that delivered it.
type stagedBlock struct {
	readyBlock       // dm is nil while the block is spilled
	off, n     int64 // location of the spilled RLP encoding in the stage file
}

// reorgStage holds the leading blocks of a side-chain reorg candidate that do
// not yet surpass the local frontier, so the block cache can drain while the
// rest of the candidate downloads. ReorgManager only accepts a side chain whose
// tail is above the frontier, so submitting this prefix alone would fail with
// ErrBatchInconclusive and drop an honest origin (LUP-185).
//
// At most memCap bytes stay in RAM. Every other block is written to a temporary
// file in dir as RLP and read back by take. reset closes and removes the file.
//
// A reorgStage belongs to one SynchroniseWith call and is not safe for
// concurrent use.
type reorgStage struct {
	dir      string // "" means os.TempDir()
	memCap   int64
	blocks   []stagedBlock
	memBytes int64 // sum of bytes of the blocks held in RAM
	file     *os.File
	fileEnd  int64
}

func newReorgStage(dir string) *reorgStage {
	return &reorgStage{dir: dir, memCap: ReorgStageMemBytes}
}

func (s *reorgStage) len() int { return len(s.blocks) }

// add appends rb to the stage. It spills rb to the stage file when keeping it
// in RAM would exceed memCap.
func (s *reorgStage) add(rb readyBlock) error {
	// rb.bytes <= memCap-memBytes cannot wrap when the estimate saturates at
	// math.MaxInt64 (LUP-189); memBytes never exceeds memCap.
	if rb.bytes <= s.memCap-s.memBytes {
		s.blocks = append(s.blocks, stagedBlock{readyBlock: rb})
		s.memBytes += rb.bytes
		return nil
	}
	enc, err := rb.dm.EncodeRLP()
	if err != nil {
		return fmt.Errorf("encode staged momentum %s: %w", rb.hash, err)
	}
	if s.file == nil {
		f, err := os.CreateTemp(s.dir, reorgStageFilePattern)
		if err != nil {
			return fmt.Errorf("create reorg stage file: %w", err)
		}
		s.file = f
		s.fileEnd = 0
	}
	if _, err := s.file.WriteAt(enc, s.fileEnd); err != nil {
		return fmt.Errorf("spill staged momentum %s: %w", rb.hash, err)
	}
	spilled := rb
	spilled.dm = nil
	s.blocks = append(s.blocks, stagedBlock{readyBlock: spilled, off: s.fileEnd, n: int64(len(enc))})
	s.fileEnd += int64(len(enc))
	return nil
}

// take returns the staged blocks in order, reading spilled blocks back from the
// stage file. Every block keeps the deliverer it was added with, spilled or
// not. It leaves the stage as it is; the caller resets it.
func (s *reorgStage) take() ([]readyBlock, error) {
	out := make([]readyBlock, 0, len(s.blocks))
	for _, sb := range s.blocks {
		rb := sb.readyBlock
		if rb.dm == nil {
			buf := make([]byte, sb.n)
			if _, err := s.file.ReadAt(buf, sb.off); err != nil {
				return nil, fmt.Errorf("read staged momentum %s: %w", rb.hash, err)
			}
			dm, err := nom.DecodeDetailedMomentumRLP(buf)
			if err != nil {
				return nil, fmt.Errorf("decode staged momentum %s: %w", rb.hash, err)
			}
			if dm.Momentum == nil || dm.Momentum.Hash != rb.hash {
				return nil, fmt.Errorf("staged momentum %s read back with a different hash", rb.hash)
			}
			rb.dm = dm
		}
		out = append(out, rb)
	}
	return out, nil
}

// reset empties the stage and closes and removes its file. It is idempotent.
func (s *reorgStage) reset() error {
	clear(s.blocks)
	s.blocks = s.blocks[:0]
	s.memBytes = 0
	if s.file == nil {
		return nil
	}
	name := s.file.Name()
	errClose := s.file.Close()
	s.file = nil
	s.fileEnd = 0
	if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.Join(errClose, err)
	}
	return errClose
}

// removeStaleReorgStageFiles deletes the stage files a crashed run left in dir.
func removeStaleReorgStageFiles(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	prefix, suffix, _ := strings.Cut(reorgStageFilePattern, "*")
	var errs []error
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
