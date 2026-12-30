import Base
import ./model.bend as M

# Executable stateful differential trace runner for Phase 5A (`escrow`).
# Usage:
#   bend test/bend/escrow/trace.bend "<cmd> <args...>" ...
#   bend test/bend/escrow/trace.bend file <path>
#   bend test/bend/escrow/trace.bend -- --file <path>
# Emits deterministic trace lines to compare against Go `//go:build bendrules` tests.

type TraceState is Data:
  TState{
    st: M.EscrowState,
    tot_in: Nat,
    tot_paid: Nat,
    tot_ref: Nat
  }

def empty_state() -> TraceState:
  TState{M.empty_escrow(), 0n, 0n, 0n}

# =============================================================================
# Parsing & Formatting Helpers
# =============================================================================

def parse_nat(s: String) -> Nat:
  Maybe.default(&2, Nat, Nat.read(s), 0n)

def parse_bool(+s: String) -> Bool:
  Bool.or(String.eq(s, "1"), Bool.or(String.eq(s, "true"), String.eq(s, "True")))

def show_bool(b: Bool) -> String:
  match b:
    case True{}:
      "True"
    case False{}:
      "False"

def show_err(e: M.EscrowErr) -> String:
  match e:
    case M.EErrNone{}:
      "None"
    case M.EErrInvalidHashType{}:
      "ErrInvalidHashType"
    case M.EErrInvalidHashDigest{}:
      "ErrInvalidHashDigest"
    case M.EErrInvalidTokenOrAmount{}:
      "ErrInvalidTokenOrAmount"
    case M.EErrInvalidExpirationTime{}:
      "ErrInvalidExpirationTime"
    case M.EErrDataNonExistent{}:
      "ErrDataNonExistent"
    case M.EErrNotUnique{}:
      "ErrNotUnique"
    case M.EErrPermissionDenied{}:
      "ErrPermissionDenied"
    case M.EErrExpired{}:
      "ErrExpired"
    case M.EErrReclaimNotDue{}:
      "ErrReclaimNotDue"
    case M.EErrRevokeNotDue{}:
      "ErrRevokeNotDue"
    case M.EErrInvalidPreimage{}:
      "ErrInvalidPreimage"
    case M.EErrInvalidPointType{}:
      "ErrInvalidPointType"
    case M.EErrInvalidPointLock{}:
      "ErrInvalidPointLock"
    case M.EErrInvalidDestination{}:
      "ErrInvalidDestination"
    case M.EErrInvalidPointSignature{}:
      "ErrInvalidPointSignature"
    case M.EErrInvalidPointScalar{}:
      "ErrInvalidPointScalar"
    case M.EErrReclaimSignatureRequired{}:
      "ErrReclaimSignatureRequired"
    case M.EErrNoReclaimLock{}:
      "ErrNoReclaimLock"
    case M.EErrInvalidStakingPeriod{}:
      "ErrInvalidStakingPeriod"
    case M.EErrStakeAlreadyRevoked{}:
      "ErrStakeAlreadyRevoked"
    case M.EErrDescendantFailed{}:
      "ErrDescendantFailed"
    case M.EErrMaxDescendantDepth{}:
      "ErrMaxDescendantDepth"

def apply_vm(ts: TraceState, +step: M.EscrowStep, desc_ok: Bool) -> M.VmExecRes & TraceState:
  match ts:
    case TState{st, tin, tpaid, tref}:
      +r = M.vm_exec_with_desc(st, step, desc_ok)
      ts1 = {TState{
        M.vm_state(r),
        Nat.add(tin, M.step_sent_amount(step)),
        Nat.add(tpaid, M.vm_payout(r)),
        Nat.add(tref, M.vm_refund(r))} : TraceState}
      (r, ts1)

# =============================================================================
# Command Evaluators (18 commands)
# =============================================================================

def eval_reset_all(ts: TraceState) -> String & TraceState:
  ("reset_all ok", empty_state())

def eval_htlc_create_go(p: M.VmExecRes & TraceState) -> String & TraceState:
  match p:
    case (+r, ts1):
      out = "htlc_create ok=" ++ show_bool(M.vm_ok(r)) ++
        " err=" ++ show_err(M.vm_err(r)) ++
        " pay=" ++ Nat.show(M.vm_payout(r)) ++
        " ref=" ++ Nat.show(M.vm_refund(r)) ++
        " hv=" ++ Nat.show(M.st_htlc_vault(M.vm_state(r)))
      (out, ts1)

def eval_htlc_create(args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match args:
    case ids <> mks <> tks <> amts <> nows <> exps <> hts <> llens <> kmss <> hls <> Nil{}:
      step = {M.StepHtlcCreate{
        parse_nat(ids), parse_nat(mks), parse_nat(tks), parse_nat(amts),
        parse_nat(nows), parse_nat(exps), parse_nat(hts), parse_nat(llens),
        parse_nat(kmss), parse_nat(hls)} : M.EscrowStep}
      eval_htlc_create_go(apply_vm(ts, step, True{}))
    case _:
      ("err htlc_create", ts)

def eval_htlc_unlock_go(p: M.VmExecRes & TraceState) -> String & TraceState:
  match p:
    case (+r, ts1):
      out = "htlc_unlock ok=" ++ show_bool(M.vm_ok(r)) ++
        " err=" ++ show_err(M.vm_err(r)) ++
        " rcp=" ++ Nat.show(M.vm_recipient(r)) ++
        " pay=" ++ Nat.show(M.vm_payout(r)) ++
        " hv=" ++ Nat.show(M.st_htlc_vault(M.vm_state(r)))
      (out, ts1)

def eval_htlc_unlock(args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match args:
    case dps <> snds <> ids <> nows <> plens <> phs <> Nil{}:
      step = {M.StepHtlcUnlock{
        parse_bool(dps), parse_nat(snds), parse_nat(ids),
        parse_nat(nows), parse_nat(plens), parse_nat(phs)} : M.EscrowStep}
      eval_htlc_unlock_go(apply_vm(ts, step, True{}))
    case _:
      ("err htlc_unlock", ts)

def eval_htlc_reclaim_go(p: M.VmExecRes & TraceState) -> String & TraceState:
  match p:
    case (+r, ts1):
      out = "htlc_reclaim ok=" ++ show_bool(M.vm_ok(r)) ++
        " err=" ++ show_err(M.vm_err(r)) ++
        " rcp=" ++ Nat.show(M.vm_recipient(r)) ++
        " pay=" ++ Nat.show(M.vm_payout(r)) ++
        " hv=" ++ Nat.show(M.st_htlc_vault(M.vm_state(r)))
      (out, ts1)

def eval_htlc_reclaim(args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match args:
    case snds <> ids <> nows <> Nil{}:
      step = {M.StepHtlcReclaim{parse_nat(snds), parse_nat(ids), parse_nat(nows)} : M.EscrowStep}
      eval_htlc_reclaim_go(apply_vm(ts, step, True{}))
    case _:
      ("err htlc_reclaim", ts)

def eval_htlc_proxy_go(+snd: Nat, p: M.VmExecRes & TraceState) -> String & TraceState:
  match p:
    case (+r, ts1):
      out = "htlc_proxy ok=" ++ show_bool(M.vm_ok(r)) ++
        " allowed=" ++ show_bool(M.proxies_allowed(M.st_proxies(M.vm_state(r)), snd))
      (out, ts1)

def eval_htlc_proxy(args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match args:
    case snds <> als <> Nil{}:
      +snd = parse_nat(snds)
      step = {M.StepHtlcSetProxy{snd, parse_bool(als)} : M.EscrowStep}
      eval_htlc_proxy_go(snd, apply_vm(ts, step, True{}))
    case _:
      ("err htlc_proxy", ts)

def eval_htlc_proxy_get(args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match args:
    case as_s <> Nil{}:
      match ts:
        case TState{+st, tin, tpaid, tref}:
          ("htlc_proxy_get " ++ show_bool(M.proxies_allowed(M.st_proxies(st), parse_nat(as_s))), TState{st, tin, tpaid, tref})
    case _:
      ("err htlc_proxy_get", ts)

def eval_ptlc_create_go(p: M.VmExecRes & TraceState) -> String & TraceState:
  match p:
    case (+r, ts1):
      out = "ptlc_create ok=" ++ show_bool(M.vm_ok(r)) ++
        " err=" ++ show_err(M.vm_err(r)) ++
        " ref=" ++ Nat.show(M.vm_refund(r)) ++
        " pv=" ++ Nat.show(M.st_ptlc_vault(M.vm_state(r)))
      (out, ts1)

def eval_ptlc_create(args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match args:
    case ids <> mks <> amts <> nows <> exps <> pts <> llens <> pls <> dsts <> dus <> hrls <> rpts <> rlens <> rpls <> Nil{}:
      step = {M.StepPtlcCreate{
        parse_nat(ids), parse_nat(mks), parse_nat(amts), parse_nat(nows), parse_nat(exps),
        parse_nat(pts), parse_nat(llens), parse_nat(pls), parse_nat(dsts), parse_bool(dus),
        parse_bool(hrls), parse_nat(rpts), parse_nat(rlens), parse_nat(rpls)} : M.EscrowStep}
      eval_ptlc_create_go(apply_vm(ts, step, True{}))
    case _:
      ("err ptlc_create", ts)

def eval_ptlc_unlock_go(p: M.VmExecRes & TraceState) -> String & TraceState:
  match p:
    case (+r, ts1):
      out = "ptlc_unlock ok=" ++ show_bool(M.vm_ok(r)) ++
        " err=" ++ show_err(M.vm_err(r)) ++
        " rcp=" ++ Nat.show(M.vm_recipient(r)) ++
        " pay=" ++ Nat.show(M.vm_payout(r)) ++
        " pv=" ++ Nat.show(M.st_ptlc_vault(M.vm_state(r)))
      (out, ts1)

def eval_ptlc_unlock(args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match args:
    case ips <> snds <> ids <> dsts <> dus <> nows <> sls <> woks <> Nil{}:
      step = {M.StepPtlcUnlock{
        parse_bool(ips), parse_nat(snds), parse_nat(ids), parse_nat(dsts), parse_bool(dus),
        parse_nat(nows), parse_nat(sls), parse_bool(woks)} : M.EscrowStep}
      eval_ptlc_unlock_go(apply_vm(ts, step, True{}))
    case _:
      ("err ptlc_unlock", ts)

def eval_ptlc_reclaim_go(p: M.VmExecRes & TraceState) -> String & TraceState:
  match p:
    case (+r, ts1):
      out = "ptlc_reclaim ok=" ++ show_bool(M.vm_ok(r)) ++
        " err=" ++ show_err(M.vm_err(r)) ++
        " rcp=" ++ Nat.show(M.vm_recipient(r)) ++
        " pay=" ++ Nat.show(M.vm_payout(r)) ++
        " pv=" ++ Nat.show(M.st_ptlc_vault(M.vm_state(r)))
      (out, ts1)

def eval_ptlc_reclaim(args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match args:
    case wss <> snds <> ids <> nows <> sls <> soks <> Nil{}:
      step = {M.StepPtlcReclaim{
        parse_bool(wss), parse_nat(snds), parse_nat(ids),
        parse_nat(nows), parse_nat(sls), parse_bool(soks)} : M.EscrowStep}
      eval_ptlc_reclaim_go(apply_vm(ts, step, True{}))
    case _:
      ("err ptlc_reclaim", ts)

def eval_stake_create_go(+mo: Nat, +amt: Nat, p: M.VmExecRes & TraceState) -> String & TraceState:
  match p:
    case (+r, ts1):
      out = "stake_create ok=" ++ show_bool(M.vm_ok(r)) ++
        " err=" ++ show_err(M.vm_err(r)) ++
        " ref=" ++ Nat.show(M.vm_refund(r)) ++
        " sv=" ++ Nat.show(M.st_stake_vault(M.vm_state(r))) ++
        " weight=" ++ Nat.show(M.stake_weight(mo, amt))
      (out, ts1)

def eval_stake_create(args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match args:
    case ids <> ows <> amts <> mss <> mos <> uss <> nows <> Nil{}:
      +amt = parse_nat(amts)
      +mo = parse_nat(mos)
      step = {M.StepStakeCreate{
        parse_nat(ids), parse_nat(ows), amt, parse_nat(mss), mo, parse_nat(uss), parse_nat(nows)} : M.EscrowStep}
      eval_stake_create_go(mo, amt, apply_vm(ts, step, True{}))
    case _:
      ("err stake_create", ts)

def eval_stake_cancel_go(p: M.VmExecRes & TraceState) -> String & TraceState:
  match p:
    case (+r, ts1):
      out = "stake_cancel ok=" ++ show_bool(M.vm_ok(r)) ++
        " err=" ++ show_err(M.vm_err(r)) ++
        " rcp=" ++ Nat.show(M.vm_recipient(r)) ++
        " pay=" ++ Nat.show(M.vm_payout(r)) ++
        " sv=" ++ Nat.show(M.st_stake_vault(M.vm_state(r)))
      (out, ts1)

def eval_stake_cancel(args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match args:
    case dps <> snds <> ids <> nows <> Nil{}:
      step = {M.StepStakeCancel{parse_bool(dps), parse_nat(snds), parse_nat(ids), parse_nat(nows)} : M.EscrowStep}
      eval_stake_cancel_go(apply_vm(ts, step, True{}))
    case _:
      ("err stake_cancel", ts)

def eval_plasma_fuse_go(+ben: Nat, p: M.VmExecRes & TraceState) -> String & TraceState:
  match p:
    case (+r, ts1):
      +s1 = M.vm_state(r)
      out = "plasma_fuse ok=" ++ show_bool(M.vm_ok(r)) ++
        " err=" ++ show_err(M.vm_err(r)) ++
        " ref=" ++ Nat.show(M.vm_refund(r)) ++
        " plv=" ++ Nat.show(M.st_plasma_vault(s1)) ++
        " ben_tot=" ++ Nat.show(M.ben_get(M.st_ben_totals(s1), ben))
      (out, ts1)

def eval_plasma_fuse(args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match args:
    case ids <> ows <> bens <> amts <> mfs <> sus <> fhs <> lbs <> Nil{}:
      +ben = parse_nat(bens)
      step = {M.StepPlasmaFuse{
        parse_nat(ids), parse_nat(ows), ben, parse_nat(amts),
        parse_nat(mfs), parse_nat(sus), parse_nat(fhs), parse_nat(lbs)} : M.EscrowStep}
      eval_plasma_fuse_go(ben, apply_vm(ts, step, True{}))
    case _:
      ("err plasma_fuse", ts)

def eval_plasma_cancel_go(p: M.VmExecRes & TraceState) -> String & TraceState:
  match p:
    case (+r, ts1):
      out = "plasma_cancel ok=" ++ show_bool(M.vm_ok(r)) ++
        " err=" ++ show_err(M.vm_err(r)) ++
        " rcp=" ++ Nat.show(M.vm_recipient(r)) ++
        " pay=" ++ Nat.show(M.vm_payout(r)) ++
        " plv=" ++ Nat.show(M.st_plasma_vault(M.vm_state(r)))
      (out, ts1)

def eval_plasma_cancel(args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match args:
    case snds <> ids <> fhs <> Nil{}:
      step = {M.StepPlasmaCancel{parse_nat(snds), parse_nat(ids), parse_nat(fhs)} : M.EscrowStep}
      eval_plasma_cancel_go(apply_vm(ts, step, True{}))
    case _:
      ("err plasma_cancel", ts)

def eval_ben_info(args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match args:
    case bens <> Nil{}:
      match ts:
        case TState{+st, tin, tpaid, tref}:
          +ben = parse_nat(bens)
          +bs = M.st_ben_totals(st)
          out = "ben_info present=" ++ show_bool(M.ben_key_present(bs, ben)) ++
            " total=" ++ Nat.show(M.ben_get(bs, ben))
          (out, TState{st, tin, tpaid, tref})
    case _:
      ("err ben_info", ts)

def eval_desc_fail_htlc_go(p: M.VmExecRes & TraceState) -> String & TraceState:
  match p:
    case (+r, ts1):
      out = "desc_fail_htlc_unlock ok=" ++ show_bool(M.vm_ok(r)) ++
        " err=" ++ show_err(M.vm_err(r)) ++
        " pay=" ++ Nat.show(M.vm_payout(r)) ++
        " ref=" ++ Nat.show(M.vm_refund(r)) ++
        " hv=" ++ Nat.show(M.st_htlc_vault(M.vm_state(r)))
      (out, ts1)

def eval_desc_fail_htlc_unlock(args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match args:
    case dps <> snds <> ids <> nows <> plens <> phs <> Nil{}:
      step = {M.StepHtlcUnlock{
        parse_bool(dps), parse_nat(snds), parse_nat(ids),
        parse_nat(nows), parse_nat(plens), parse_nat(phs)} : M.EscrowStep}
      eval_desc_fail_htlc_go(apply_vm(ts, step, False{}))
    case _:
      ("err desc_fail_htlc_unlock", ts)

def eval_vaults(ts: TraceState) -> String & TraceState:
  match ts:
    case TState{+st, +tin, +tpaid, +tref}:
      out = "vaults locked=" ++ Nat.show(M.total_locked_entries(st)) ++
        " vaults=" ++ Nat.show(M.total_vault_balances(st)) ++
        " match=" ++ show_bool(M.vaults_match_entries(st)) ++
        " in=" ++ Nat.show(tin) ++
        " paid=" ++ Nat.show(tpaid) ++
        " ref=" ++ Nat.show(tref)
      (out, TState{st, tin, tpaid, tref})

def eval_windows(args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match args:
    case nows <> exps <> Nil{}:
      +now = parse_nat(nows)
      +exp = parse_nat(exps)
      out = "windows h_un=" ++ show_bool(M.htlc_unlock_window(now, exp)) ++
        " h_re=" ++ show_bool(M.htlc_reclaim_window(now, exp)) ++
        " p_un=" ++ show_bool(M.ptlc_unlock_window(now, exp)) ++
        " p_re=" ++ show_bool(M.ptlc_reclaim_window(now, exp)) ++
        " s_due=" ++ show_bool(M.stake_cancel_due(now, exp)) ++
        " pl_due=" ++ show_bool(M.plasma_cancel_due(now, exp))
      (out, ts)
    case _:
      ("err windows", ts)

def eval_story(ts: TraceState) -> String & TraceState:
  ("story " ++ show_bool(M.story_escrow_pipeline()), ts)

# =============================================================================
# Command Dispatch Chain (18 commands)
# =============================================================================

def dispatch_17(hit: Bool, ts: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_story(ts)
    case False{}:
      ("err unknown", ts)

def dispatch_16(hit: Bool, +cmd: String, args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_windows(args, ts)
    case False{}:
      dispatch_17(String.eq(cmd, "story"), ts)

def dispatch_15(hit: Bool, +cmd: String, args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_vaults(ts)
    case False{}:
      dispatch_16(String.eq(cmd, "windows"), cmd, args, ts)

def dispatch_14(hit: Bool, +cmd: String, args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_desc_fail_htlc_unlock(args, ts)
    case False{}:
      dispatch_15(String.eq(cmd, "vaults"), cmd, args, ts)

def dispatch_13(hit: Bool, +cmd: String, args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_ben_info(args, ts)
    case False{}:
      dispatch_14(String.eq(cmd, "desc_fail_htlc_unlock"), cmd, args, ts)

def dispatch_12(hit: Bool, +cmd: String, args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_plasma_cancel(args, ts)
    case False{}:
      dispatch_13(String.eq(cmd, "ben_info"), cmd, args, ts)

def dispatch_11(hit: Bool, +cmd: String, args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_plasma_fuse(args, ts)
    case False{}:
      dispatch_12(String.eq(cmd, "plasma_cancel"), cmd, args, ts)

def dispatch_10(hit: Bool, +cmd: String, args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_stake_cancel(args, ts)
    case False{}:
      dispatch_11(String.eq(cmd, "plasma_fuse"), cmd, args, ts)

def dispatch_9(hit: Bool, +cmd: String, args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_stake_create(args, ts)
    case False{}:
      dispatch_10(String.eq(cmd, "stake_cancel"), cmd, args, ts)

def dispatch_8(hit: Bool, +cmd: String, args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_ptlc_reclaim(args, ts)
    case False{}:
      dispatch_9(String.eq(cmd, "stake_create"), cmd, args, ts)

def dispatch_7(hit: Bool, +cmd: String, args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_ptlc_unlock(args, ts)
    case False{}:
      dispatch_8(String.eq(cmd, "ptlc_reclaim"), cmd, args, ts)

def dispatch_6(hit: Bool, +cmd: String, args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_ptlc_create(args, ts)
    case False{}:
      dispatch_7(String.eq(cmd, "ptlc_unlock"), cmd, args, ts)

def dispatch_5(hit: Bool, +cmd: String, args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_htlc_proxy_get(args, ts)
    case False{}:
      dispatch_6(String.eq(cmd, "ptlc_create"), cmd, args, ts)

def dispatch_4(hit: Bool, +cmd: String, args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_htlc_proxy(args, ts)
    case False{}:
      dispatch_5(String.eq(cmd, "htlc_proxy_get"), cmd, args, ts)

def dispatch_3(hit: Bool, +cmd: String, args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_htlc_reclaim(args, ts)
    case False{}:
      dispatch_4(String.eq(cmd, "htlc_proxy"), cmd, args, ts)

def dispatch_2(hit: Bool, +cmd: String, args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_htlc_unlock(args, ts)
    case False{}:
      dispatch_3(String.eq(cmd, "htlc_reclaim"), cmd, args, ts)

def dispatch_1(hit: Bool, +cmd: String, args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_htlc_create(args, ts)
    case False{}:
      dispatch_2(String.eq(cmd, "htlc_unlock"), cmd, args, ts)

def dispatch_0(hit: Bool, +cmd: String, args: List<&2, String>, ts: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_reset_all(ts)
    case False{}:
      dispatch_1(String.eq(cmd, "htlc_create"), cmd, args, ts)

def dispatch_cmd(+cmd: String, args: List<&2, String>, ts: TraceState) -> String & TraceState:
  dispatch_0(String.eq(cmd, "reset_all"), cmd, args, ts)

# =============================================================================
# CLI & File Trace Driver
# =============================================================================

def eval_tokens(toks: List<&2, String>, ts: TraceState) -> String & TraceState:
  match toks:
    case Nil{}:
      ("", ts)
    case cmd <> args:
      dispatch_cmd(cmd, args, ts)

def eval_line_go(empty: Bool, t: String, ts: TraceState) -> String & TraceState:
  match empty:
    case True{}:
      ("", ts)
    case False{}:
      eval_tokens(String.split(t, ' '), ts)

def eval_line(line: String, ts: TraceState) -> String & TraceState:
  +t = String.trim(line)
  eval_line_go(String.is_empty(t), t, ts)

def print_if_nonempty(empty: Bool, out: String) -> IO(Unit):
  match empty:
    case True{}:
      IO.pure(Unit, Unit{})
    case False{}:
      IO.print(out)

def eval_lines_step(res: String & TraceState, cont: TraceState -> IO(Unit)) -> IO(Unit):
  (+out, ts1) = res
  do IO<Unit>:
    print_if_nonempty(String.is_empty(out), out)
    cont(ts1)

def run_lines(lines: List<&2, String>, ts: TraceState) -> IO(Unit):
  match lines:
    case Nil{}:
      IO.pure(Unit, Unit{})
    case h <> t:
      eval_lines_step(eval_line(h, ts), ts1 => run_lines(t, ts1))

def run_file_read(fr: File & Result<&1, &1, U32 & String, String>) -> IO(Unit):
  (f2, res) = fr
  do IO<Unit>:
    content : String <- IO.pass(String, res)
    File.close(f2)
    run_lines(String.lines(content), empty_state())

def run_file(path: String) -> IO(Unit):
  do IO<Unit>:
    f : File <- IO.try(File, File.open(path, "r"))
    fr : File & Result<&1, &1, U32 & String, String> <- File.read(f, 1048576)
    run_file_read(fr)

def to_data_list(xs: List<String>) -> List<&2, String>:
  match xs:
    case Nil{}:
      Nil{}
    case h <> t:
      h <> to_data_list(t)

def run_args_maybe_file(is_file: Bool, path: String, fallback: List<&2, String>) -> IO(Unit):
  match is_file:
    case True{}:
      run_file(path)
    case False{}:
      run_lines(fallback, empty_state())

def run_args_strip_dd(is_dd: Bool, rest: List<&2, String>, orig: List<&2, String>) -> IO(Unit):
  match is_dd:
    case True{}:
      match rest:
        case +flag <> +path <> Nil{}:
          run_args_maybe_file(Bool.or(String.eq(flag, "file"), String.eq(flag, "--file")), path, [flag, path])
        case other:
          run_lines(other, empty_state())
    case False{}:
      run_lines(orig, empty_state())

def run_args(args: List<&2, String>) -> IO(Unit):
  match args:
    case Nil{}:
      IO.pure(Unit, Unit{})
    case +flag <> +path <> Nil{}:
      run_args_maybe_file(Bool.or(String.eq(flag, "file"), String.eq(flag, "--file")), path, [flag, path])
    case +first <> +rest:
      run_args_strip_dd(String.eq(first, "--"), rest, first <> rest)

def main() -> IO(Unit):
  do IO<Unit>:
    raw : List<String> <- IO.args()
    run_args(List.tail(&2, String, to_data_list(raw)))
