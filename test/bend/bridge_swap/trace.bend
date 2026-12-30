import Base
import ./model.bend as M

# Executable stateful differential trace runner for Phase 5B (`bridge_swap`).
# Usage:
#   bend test/bend/bridge_swap/trace.bend "<cmd> <args...>" ...
#   bend test/bend/bridge_swap/trace.bend file <path>
#   bend test/bend/bridge_swap/trace.bend -- --file <path>
# Emits deterministic trace lines for Go `//go:build bendrules` tests.

type TraceState is Data:
  TState{
    swaps: List<&2, M.SwapEntry>,
    wvault: M.WrapVault,
    bstate: M.BridgeState,
    cstate: M.ChallengeState
  }

def empty_state() -> TraceState:
  TState{Nil{}, M.WVault{0n, 0n, 0n}, M.BState{Nil{}, 0n}, M.CState{0n, 0n}}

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

def parse_nat_items(items: List<&2, String>) -> List<&2, Nat>:
  match items:
    case Nil{}:
      Nil{}
    case it <> rest:
      parse_nat(it) <> parse_nat_items(rest)

def parse_nat_csv_go(is_empty: Bool, s: String) -> List<&2, Nat>:
  match is_empty:
    case True{}:
      Nil{}
    case False{}:
      parse_nat_items(String.split(s, ','))

def parse_nat_csv(+s: String) -> List<&2, Nat>:
  parse_nat_csv_go(Bool.or(String.is_empty(s), String.eq(s, "-")), s)

def show_nat_join(xs: List<&2, Nat>) -> String:
  match xs:
    case Nil{}:
      ""
    case x <> Nil{}:
      Nat.show(x)
    case x <> h <> t:
      Nat.show(x) ++ "," ++ show_nat_join(h <> t)

def show_nat_csv(xs: List<&2, Nat>) -> String:
  match xs:
    case Nil{}:
      "-"
    case h <> t:
      show_nat_join(h <> t)

def show_swap_status(st: M.SwapStatus) -> String:
  match st:
    case M.SwapOk{}:
      "Ok"
    case M.SwapErrMissing{}:
      "ErrMissing"

def show_bridge_status(st: M.BridgeStatus) -> String:
  match st:
    case M.BOk{}:
      "Ok"
    case M.BErrHalted{}:
      "ErrHalted"
    case M.BErrDuplicate{}:
      "ErrDuplicate"
    case M.BErrMissing{}:
      "ErrMissing"
    case M.BErrInvalidAmount{}:
      "ErrInvalidAmount"
    case M.BErrAlreadyRedeemed{}:
      "ErrAlreadyRedeemed"
    case M.BErrRevoked{}:
      "ErrRevoked"
    case M.BErrPairRejected{}:
      "ErrPairRejected"
    case M.BErrDelayNotElapsed{}:
      "ErrDelayNotElapsed"
    case M.BErrInsufficientVault{}:
      "ErrInsufficientVault"

def show_tc_status(st: M.TCStatus) -> String:
  match st:
    case M.TCStarted{}:
      "Started"
    case M.TCNotDue{}:
      "NotDue"
    case M.TCExecuted{}:
      "Executed"

# =============================================================================
# Command Evaluators (20 commands)
# =============================================================================

def eval_reset_all(st: TraceState) -> String & TraceState:
  ("reset_all ok", empty_state())

# --- Swap ---

def eval_swap_decay(args: List<&2, String>, st: TraceState) -> String & TraceState:
  match args:
    case es <> amts <> Nil{}:
      +pct = M.swap_decay_pct(parse_nat(es))
      out = "swap_decay pct=" ++ Nat.show(pct) ++ " out=" ++ Nat.show(M.swap_apply_decay(parse_nat(amts), pct))
      (out, st)
    case _:
      ("err swap_decay", st)

def eval_swap_seed(args: List<&2, String>, st: TraceState) -> String & TraceState:
  match args:
    case ks <> zs <> qs <> Nil{}:
      match st:
        case TState{sws, wv, bs, cs}:
          +k = parse_nat(ks)
          +z = parse_nat(zs)
          +q = parse_nat(qs)
          sws1 = M.swap_put(sws, k, z, q)
          out = "swap_seed ok kid=" ++ Nat.show(k) ++ " znn=" ++ Nat.show(z) ++ " qsr=" ++ Nat.show(q)
          (out, TState{sws1, wv, bs, cs})
    case _:
      ("err swap_seed", st)

def eval_swap_claim(args: List<&2, String>, st: TraceState) -> String & TraceState:
  match args:
    case ks <> es <> Nil{}:
      match st:
        case TState{sws, wv, bs, cs}:
          +res = M.swap_retrieve(sws, parse_nat(ks), parse_nat(es))
          out = "swap_claim " ++ show_swap_status(M.sres_status(res))
            ++ " znn=" ++ Nat.show(M.sres_znn(res))
            ++ " qsr=" ++ Nat.show(M.sres_qsr(res))
          (out, TState{M.sres_entries(res), wv, bs, cs})
    case _:
      ("err swap_claim", st)

# --- Bridge Wrap ---

def eval_wrap_reset(args: List<&2, String>, st: TraceState) -> String & TraceState:
  match args:
    case ls <> fs <> bs_s <> Nil{}:
      match st:
        case TState{sws, _, bs, cs}:
          +l = parse_nat(ls)
          +f = parse_nat(fs)
          +b = parse_nat(bs_s)
          out = "wrap_reset ok locked=" ++ Nat.show(l) ++ " fees=" ++ Nat.show(f) ++ " burned=" ++ Nat.show(b)
          (out, TState{sws, M.WVault{l, f, b}, bs, cs})
    case _:
      ("err wrap_reset", st)

def eval_wrap(args: List<&2, String>, st: TraceState) -> String & TraceState:
  match args:
    case ows <> amts <> fps <> bps_s <> Nil{}:
      match st:
        case TState{sws, wv, bs, cs}:
          +res = M.bridge_wrap(parse_bool(ows), parse_nat(amts), parse_nat(fps), parse_nat(bps_s), wv)
          +v1 = M.wres_vault(res)
          out = "wrap fee=" ++ Nat.show(M.wres_fee(res))
            ++ " net=" ++ Nat.show(M.wres_net(res))
            ++ " burn=" ++ Nat.show(M.wres_burn_delta(res))
            ++ " lock=" ++ Nat.show(M.wres_lock_delta(res))
            ++ " v_locked=" ++ Nat.show(M.wvault_locked(v1))
            ++ " v_fees=" ++ Nat.show(M.wvault_fees(v1))
            ++ " v_burned=" ++ Nat.show(M.wvault_burned(v1))
          (out, TState{sws, v1, bs, cs})
    case _:
      ("err wrap", st)

# --- Bridge CanPerformAction, Unwrap, Revoke, Redeem ---

def eval_can_act(args: List<&2, String>, st: TraceState) -> String & TraceState:
  match args:
    case ins <> ngs <> hls <> uas <> uds <> fhs <> ors <> Nil{}:
      ok = M.bridge_can_perform_action(
        parse_bool(ins), parse_nat(ngs), parse_bool(hls),
        parse_nat(uas), parse_nat(uds), parse_nat(fhs), parse_bool(ors))
      ("can_act " ++ show_bool(ok), st)
    case _:
      ("err can_act", st)

def eval_br_reset(args: List<&2, String>, st: TraceState) -> String & TraceState:
  match args:
    case ls <> Nil{}:
      match st:
        case TState{sws, wv, _, cs}:
          +l = parse_nat(ls)
          ("br_reset ok locked=" ++ Nat.show(l), TState{sws, wv, M.BState{Nil{}, l}, cs})
    case _:
      ("err br_reset", st)

def eval_br_unwrap(args: List<&2, String>, st: TraceState) -> String & TraceState:
  match args:
    case cas <> txs <> lis <> rhs <> amts <> ows <> Nil{}:
      match st:
        case TState{sws, wv, bs, cs}:
          +res = M.bridge_unwrap(parse_bool(cas), bs, parse_nat(txs), parse_nat(lis), parse_nat(rhs), parse_nat(amts), parse_bool(ows))
          +bs1 = M.bres_state(res)
          out = "br_unwrap " ++ show_bridge_status(M.bres_status(res)) ++ " locked=" ++ Nat.show(M.bstate_locked(bs1))
          (out, TState{sws, wv, bs1, cs})
    case _:
      ("err br_unwrap", st)

def eval_br_revoke(args: List<&2, String>, st: TraceState) -> String & TraceState:
  match args:
    case txs <> lis <> Nil{}:
      match st:
        case TState{sws, wv, bs, cs}:
          +res = M.bridge_revoke_unwrap(bs, parse_nat(txs), parse_nat(lis))
          +bs1 = M.bres_state(res)
          out = "br_revoke " ++ show_bridge_status(M.bres_status(res)) ++ " locked=" ++ Nat.show(M.bstate_locked(bs1))
          (out, TState{sws, wv, bs1, cs})
    case _:
      ("err br_revoke", st)

def eval_br_redeem(args: List<&2, String>, st: TraceState) -> String & TraceState:
  match args:
    case cas <> txs <> lis <> fhs <> dls <> Nil{}:
      match st:
        case TState{sws, wv, bs, cs}:
          +res = M.bridge_redeem(parse_bool(cas), bs, parse_nat(txs), parse_nat(lis), parse_nat(fhs), parse_nat(dls))
          +bs1 = M.bres_state(res)
          out = "br_redeem " ++ show_bridge_status(M.bres_status(res))
            ++ " paid=" ++ Nat.show(M.bres_paid(res))
            ++ " locked=" ++ Nat.show(M.bstate_locked(bs1))
          (out, TState{sws, wv, bs1, cs})
    case _:
      ("err br_redeem", st)

# --- TimeChallenge & Guardians ---

def eval_tc_reset(args: List<&2, String>, st: TraceState) -> String & TraceState:
  match args:
    case hs <> shs <> Nil{}:
      match st:
        case TState{sws, wv, bs, _}:
          +h = parse_nat(hs)
          +sh = parse_nat(shs)
          ("tc_reset ok hash=" ++ Nat.show(h) ++ " start=" ++ Nat.show(sh), TState{sws, wv, bs, M.CState{h, sh}})
    case _:
      ("err tc_reset", st)

def eval_tc_step(args: List<&2, String>, st: TraceState) -> String & TraceState:
  match args:
    case phs <> dls <> fhs <> Nil{}:
      match st:
        case TState{sws, wv, bs, cs}:
          +res = M.time_challenge_step(cs, parse_nat(phs), parse_nat(dls), parse_nat(fhs))
          +cs1 = M.tcres_state(res)
          out = "tc_step " ++ show_tc_status(M.tcres_status(res))
            ++ " hash=" ++ Nat.show(M.cstate_hash(cs1))
            ++ " start=" ++ Nat.show(M.cstate_start(cs1))
          (out, TState{sws, wv, bs, cs1})
    case _:
      ("err tc_step", st)

def eval_guardian_maj(args: List<&2, String>, st: TraceState) -> String & TraceState:
  match args:
    case vs <> ns <> Nil{}:
      ("guardian_maj " ++ show_bool(M.guardian_majority_reached(parse_nat(vs), parse_nat(ns))), st)
    case _:
      ("err guardian_maj", st)

# --- Liquidity ---

def eval_liq_tuples(args: List<&2, String>, st: TraceState) -> String & TraceState:
  match args:
    case dps <> zcs <> qcs <> bps_s <> mcs <> Nil{}:
      ok = M.validate_liquidity_tuples(parse_bool(dps), parse_nat_csv(zcs), parse_nat_csv(qcs), parse_nat(bps_s), parse_nat(mcs))
      ("liq_tuples " ++ show_bool(ok), st)
    case _:
      ("err liq_tuples", st)

def eval_liq_weight(args: List<&2, String>, st: TraceState) -> String & TraceState:
  match args:
    case amts <> ms <> Nil{}:
      +m = parse_nat(ms)
      out = "liq_weight valid=" ++ show_bool(M.liq_months_valid(m))
        ++ " weighted=" ++ Nat.show(M.liq_weighted_amount(parse_nat(amts), m))
      (out, st)
    case _:
      ("err liq_weight", st)

def eval_liq_dist(args: List<&2, String>, st: TraceState) -> String & TraceState:
  match args:
    case ps <> wcs <> Nil{}:
      +p = parse_nat(ps)
      +ws = parse_nat_csv(wcs)
      out = "liq_dist shares=" ++ show_nat_csv(M.liq_distribute(p, ws))
        ++ " rem=" ++ Nat.show(M.liq_unallocated_remainder(p, ws))
      (out, st)
    case _:
      ("err liq_dist", st)

def eval_liq_legacy(args: List<&2, String>, st: TraceState) -> String & TraceState:
  match args:
    case ds <> les <> Nil{}:
      +r = M.legacy_liq_update(parse_nat(ds), parse_nat(les))
      out = "liq_legacy last=" ++ Nat.show(M.lures_last_ep(r))
        ++ " blocks=" ++ Nat.show(M.lures_emitted_blocks(r))
        ++ " paid=" ++ Nat.show(M.lures_paid(r))
        ++ " skipped=" ++ Nat.show(M.lures_skipped(r))
      (out, st)
    case _:
      ("err liq_legacy", st)

def eval_liq_post(args: List<&2, String>, st: TraceState) -> String & TraceState:
  match args:
    case ds <> hls <> les <> ps <> wcs <> Nil{}:
      +r = M.post_spork_liq_update(parse_nat(ds), parse_bool(hls), parse_nat(les), parse_nat(ps), parse_nat_csv(wcs))
      out = "liq_post last=" ++ Nat.show(M.psl_last_ep(r))
        ++ " paid=" ++ Nat.show(M.psl_paid(r))
        ++ " skipped=" ++ Nat.show(M.psl_skipped(r))
        ++ " user=" ++ Nat.show(M.psl_user_paid(r))
        ++ " contract=" ++ Nat.show(M.psl_contract_minted(r))
      (out, st)
    case _:
      ("err liq_post", st)

def eval_story(st: TraceState) -> String & TraceState:
  ("story " ++ show_bool(M.story_bridge_swap()), st)

# =============================================================================
# Command Dispatch Chain (20 commands)
# =============================================================================

def dispatch_19(hit: Bool, st: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_story(st)
    case False{}:
      ("err unknown", st)

def dispatch_18(hit: Bool, +cmd: String, args: List<&2, String>, st: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_liq_post(args, st)
    case False{}:
      dispatch_19(String.eq(cmd, "story"), st)

def dispatch_17(hit: Bool, +cmd: String, args: List<&2, String>, st: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_liq_legacy(args, st)
    case False{}:
      dispatch_18(String.eq(cmd, "liq_post"), cmd, args, st)

def dispatch_16(hit: Bool, +cmd: String, args: List<&2, String>, st: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_liq_dist(args, st)
    case False{}:
      dispatch_17(String.eq(cmd, "liq_legacy"), cmd, args, st)

def dispatch_15(hit: Bool, +cmd: String, args: List<&2, String>, st: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_liq_weight(args, st)
    case False{}:
      dispatch_16(String.eq(cmd, "liq_dist"), cmd, args, st)

def dispatch_14(hit: Bool, +cmd: String, args: List<&2, String>, st: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_liq_tuples(args, st)
    case False{}:
      dispatch_15(String.eq(cmd, "liq_weight"), cmd, args, st)

def dispatch_13(hit: Bool, +cmd: String, args: List<&2, String>, st: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_guardian_maj(args, st)
    case False{}:
      dispatch_14(String.eq(cmd, "liq_tuples"), cmd, args, st)

def dispatch_12(hit: Bool, +cmd: String, args: List<&2, String>, st: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_tc_step(args, st)
    case False{}:
      dispatch_13(String.eq(cmd, "guardian_maj"), cmd, args, st)

def dispatch_11(hit: Bool, +cmd: String, args: List<&2, String>, st: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_tc_reset(args, st)
    case False{}:
      dispatch_12(String.eq(cmd, "tc_step"), cmd, args, st)

def dispatch_10(hit: Bool, +cmd: String, args: List<&2, String>, st: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_br_redeem(args, st)
    case False{}:
      dispatch_11(String.eq(cmd, "tc_reset"), cmd, args, st)

def dispatch_9(hit: Bool, +cmd: String, args: List<&2, String>, st: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_br_revoke(args, st)
    case False{}:
      dispatch_10(String.eq(cmd, "br_redeem"), cmd, args, st)

def dispatch_8(hit: Bool, +cmd: String, args: List<&2, String>, st: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_br_unwrap(args, st)
    case False{}:
      dispatch_9(String.eq(cmd, "br_revoke"), cmd, args, st)

def dispatch_7(hit: Bool, +cmd: String, args: List<&2, String>, st: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_br_reset(args, st)
    case False{}:
      dispatch_8(String.eq(cmd, "br_unwrap"), cmd, args, st)

def dispatch_6(hit: Bool, +cmd: String, args: List<&2, String>, st: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_can_act(args, st)
    case False{}:
      dispatch_7(String.eq(cmd, "br_reset"), cmd, args, st)

def dispatch_5(hit: Bool, +cmd: String, args: List<&2, String>, st: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_wrap(args, st)
    case False{}:
      dispatch_6(String.eq(cmd, "can_act"), cmd, args, st)

def dispatch_4(hit: Bool, +cmd: String, args: List<&2, String>, st: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_wrap_reset(args, st)
    case False{}:
      dispatch_5(String.eq(cmd, "wrap"), cmd, args, st)

def dispatch_3(hit: Bool, +cmd: String, args: List<&2, String>, st: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_swap_claim(args, st)
    case False{}:
      dispatch_4(String.eq(cmd, "wrap_reset"), cmd, args, st)

def dispatch_2(hit: Bool, +cmd: String, args: List<&2, String>, st: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_swap_seed(args, st)
    case False{}:
      dispatch_3(String.eq(cmd, "swap_claim"), cmd, args, st)

def dispatch_1(hit: Bool, +cmd: String, args: List<&2, String>, st: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_swap_decay(args, st)
    case False{}:
      dispatch_2(String.eq(cmd, "swap_seed"), cmd, args, st)

def dispatch_0(hit: Bool, +cmd: String, args: List<&2, String>, st: TraceState) -> String & TraceState:
  match hit:
    case True{}:
      eval_reset_all(st)
    case False{}:
      dispatch_1(String.eq(cmd, "swap_decay"), cmd, args, st)

def dispatch_cmd(+cmd: String, args: List<&2, String>, st: TraceState) -> String & TraceState:
  dispatch_0(String.eq(cmd, "reset_all"), cmd, args, st)

# =============================================================================
# CLI & File Runner
# =============================================================================

def eval_tokens(toks: List<&2, String>, st: TraceState) -> String & TraceState:
  match toks:
    case Nil{}:
      ("", st)
    case cmd <> args:
      dispatch_cmd(cmd, args, st)

def eval_line_go(empty: Bool, t: String, st: TraceState) -> String & TraceState:
  match empty:
    case True{}:
      ("", st)
    case False{}:
      eval_tokens(String.split(t, ' '), st)

def eval_line(line: String, st: TraceState) -> String & TraceState:
  +t = String.trim(line)
  eval_line_go(String.is_empty(t), t, st)

def print_if_nonempty(empty: Bool, out: String) -> IO(Unit):
  match empty:
    case True{}:
      IO.pure(Unit, Unit{})
    case False{}:
      IO.print(out)

def eval_lines_step(res: String & TraceState, cont: TraceState -> IO(Unit)) -> IO(Unit):
  (+out, st1) = res
  do IO<Unit>:
    print_if_nonempty(String.is_empty(out), out)
    cont(st1)

def run_lines(lines: List<&2, String>, st: TraceState) -> IO(Unit):
  match lines:
    case Nil{}:
      IO.pure(Unit, Unit{})
    case h <> t:
      eval_lines_step(eval_line(h, st), st1 => run_lines(t, st1))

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

def run_args(args: List<&2, String>) -> IO(Unit):
  match args:
    case Nil{}:
      IO.pure(Unit, Unit{})
    case +flag <> +path <> Nil{}:
      run_args_maybe_file(Bool.or(String.eq(flag, "file"), String.eq(flag, "--file")), path, [flag, path])
    case other:
      run_lines(other, empty_state())

def main() -> IO(Unit):
  do IO<Unit>:
    raw : List<String> <- IO.args()
    run_args(List.tail(&2, String, to_data_list(raw)))
