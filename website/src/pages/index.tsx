import type {ReactNode} from 'react';
import Link from '@docusaurus/Link';
import Layout from '@theme/Layout';
import styles from './index.module.css';

interface DocCard {
  index: string;
  title: string;
  desc: string;
  to: string;
  cta: string;
}

const CARDS: DocCard[] = [
  {
    index: '01 · SETUP',
    title: 'Quick Start & Node Operations',
    desc: 'Build pure-Go znnd, libznn C-ABI, devnet-keygen, genesishash, and plasma-setvars from source. Sync Alphanet or configure a Pillar validator.',
    to: '/docs/getting-started/installation',
    cta: 'Install & run →',
  },
  {
    index: '02 · DAG',
    title: 'L0–L9 Acyclic Package DAG',
    desc: 'Explore the strictly acyclic modern Go 1.26 architecture with only 6 direct dependencies and hand-rolled pure-Go consensus cryptography.',
    to: '/docs/architecture/package-dag',
    cta: 'View architecture →',
  },
  {
    index: '03 · PERF',
    title: 'Why go-zenon-v1 Beats zenon-rs 4.5×–7×',
    desc: 'TL;DR & deep LLM refactoring blueprint comparing Pebble v2, 256-momentum coalescing, FlatOverlay, and the 4-stage pipeline vs zenon-rs.',
    to: '/docs/developers/go-zenon-v1-vs-zenon-rs-architecture',
    cta: 'Read blueprint →',
  },
  {
    index: '04 · API',
    title: 'JSON-RPC, WebSocket & Contracts',
    desc: 'Complete HTTP (35997) and WebSocket (35998) API reference across 15 namespaces, 82 methods, and all 12 embedded NoM contracts.',
    to: '/docs/reference/json-rpc-api',
    cta: 'Browse API →',
  },
  {
    index: '05 · PROOFS',
    title: 'Bend 2.0.40 + Lean 4.34.0 Proofs',
    desc: '11 formal suites: 163 universal laws, 1,709 proofs/lemmas, 196 witnessed mutants, and 48 compile-time Go -overlay fault checks.',
    to: '/docs/verification/bend-formal-verification',
    cta: 'Explore proofs →',
  },
  {
    index: '06 · FUZZING',
    title: 'Mixed-Validator Adversarial Fuzzing',
    desc: '52.67M+ native Go fuzz executions plus 10-phase 6-node clusters (2-way & 3-way with go-zenon + zenon-rs) with 0 chain splits.',
    to: '/docs/verification/mixed-testnet-fuzzing',
    cta: 'Run the testbed →',
  },
];

export default function Home(): ReactNode {
  return (
    <Layout
      title="go-zenon-v1 · Clean-Room Modern-Go Network of Momentum Node"
      description="Clean-room modern-Go (Go 1.26) full node and Pillar validator for the Zenon Network of Momentum with Pebble v2, hand-rolled consensus crypto, and Bend 2.0.40 + Lean 4.34.0 formal verification.">
      <main className={styles.page}>
        {/* Hero Card */}
        <section className={styles.heroCard}>
          <div className={styles.heroTop}>
            <span className="znn-chip znn-chip-ok">
              <span className="znn-dot" />
              RELEASE CANDIDATE · ALPHANET (CHAIN 1) PARITY
            </span>
            <span className="znn-chip znn-chip-wait">
              GO 1.26 · PEBBLE V2 · 6 DIRECT DEPS
            </span>
            <span className="znn-chip znn-chip-pink">
              163 BEND LAWS · LEAN VERIFIED
            </span>
          </div>

          <div className={styles.heroMain}>
            <div>
              <h1 className={styles.heroTitle}>
                Zenon Network of Momentum,{' '}
                <span className={styles.heroAccent}>
                  re-engineered in Go 1.26.
                </span>
              </h1>
              <p className={styles.heroSub}>
                <strong>go-zenon-v1</strong> is a ground-up, clean-room Go
                implementation of the Zenon Network of Momentum—combining
                crash-durable <code>pebble/v2</code>, a 4-stage parallel sync
                pipeline, hand-rolled pure-Go consensus cryptography, and
                machine-checked Bend + Lean proofs.
              </p>
              <div className={styles.heroActions}>
                <Link className={styles.btnPrimary} to="/docs/intro">
                  Read the Docs
                </Link>
                <Link
                  className={styles.btnSecondary}
                  to="/spec/01-PERFORMANCE-FORENSICS">
                  Rewrite Spec (01–10)
                </Link>
                <Link
                  className={styles.btnSecondary}
                  to="pathname:///llms.txt">
                  llms.txt ↗
                </Link>
                <Link
                  className={styles.btnSecondary}
                  href="https://github.com/zenon-network/go-zenon/tree/main">
                  GitHub ↗
                </Link>
              </div>
            </div>

            <div className={styles.termCard}>
              <div className={styles.termHd}>
                <span>QUICKSTART · GO 1.26+</span>
                <span>ZNND</span>
              </div>
              <pre className={styles.termBody}>
                <code>
                  <span className={styles.termComment}>
                    # Build pure-Go full node &amp; validator daemon
                  </span>
                  {'\n'}
                  <span className={styles.termPrompt}>$ </span>
                  git clone --branch main https://github.com/zenon-network/go-zenon.git{'\n'}
                  <span className={styles.termPrompt}>$ </span>
                  cd go-zenon &amp;&amp; CGO_ENABLED=0 go build -o ./bin/znnd
                  ./cmd/znnd{'\n\n'}
                  <span className={styles.termComment}>
                    # Sync Zenon Alphanet in an isolated Pebble v2 data dir
                  </span>
                  {'\n'}
                  <span className={styles.termPrompt}>$ </span>
                  ./bin/znnd --data ~/.znn-v1{'\n\n'}
                  <span className={styles.termComment}>
                    # Query frontier momentum via HTTP JSON-RPC
                  </span>
                  {'\n'}
                  <span className={styles.termPrompt}>$ </span>
                  curl -s localhost:35997 -d &apos;
                  {`{"jsonrpc":"2.0","id":1,"method":"ledger.getFrontierMomentum","params":[]}`}
                  &apos;
                </code>
              </pre>
            </div>
          </div>
        </section>

        {/* Telemetry Metric Strip */}
        <section className={styles.stripCard} aria-label="Verification metrics">
          <div className={styles.stat}>
            <span className={styles.statLabel}>Alphanet Tip</span>
            <span className={`${styles.statValue} ${styles.statZnn}`}>
              14.77M+
            </span>
          </div>
          <div className={styles.stat}>
            <span className={styles.statLabel}>Bend Laws</span>
            <span className={`${styles.statValue} ${styles.statQsr}`}>
              163 / 11
            </span>
          </div>
          <div className={styles.stat}>
            <span className={styles.statLabel}>Mutants / Faults</span>
            <span className={`${styles.statValue} ${styles.statZnn}`}>
              196 / 48
            </span>
          </div>
          <div className={styles.stat}>
            <span className={styles.statLabel}>Go Fuzz Execs</span>
            <span className={styles.statValue}>52.67M+</span>
          </div>
          <div className={styles.stat}>
            <span className={styles.statLabel}>Contracts / Sporks</span>
            <span className={styles.statValue}>12 / 8</span>
          </div>
          <div className={styles.stat}>
            <span className={styles.statLabel}>Direct Deps</span>
            <span className={`${styles.statValue} ${styles.statPink}`}>6</span>
          </div>
        </section>

        {/* Documentation Navigation Cards */}
        <section className={styles.grid}>
          {CARDS.map((card) => (
            <Link key={card.to} className={styles.card} to={card.to}>
              <div className={styles.cardHd}>
                <span>{card.title}</span>
                <span className={styles.cardTag}>{card.index}</span>
              </div>
              <div className={styles.cardBd}>
                <p className={styles.cardDesc}>{card.desc}</p>
                <span className={styles.cardLink}>{card.cta}</span>
              </div>
            </Link>
          ))}
        </section>

        {/* Verification Matrix Card */}
        <section className={styles.matrixCard}>
          <div className={styles.cardHd}>
            <span>Differential &amp; Formal Verification Matrix</span>
            <span className={styles.cardTag}>4 LAYERS OF PROOF</span>
          </div>
          <table className={styles.matrixTable}>
            <thead>
              <tr>
                <th>Layer</th>
                <th>Scope</th>
                <th>Result</th>
                <th>Status</th>
              </tr>
            </thead>
            <tbody>
              <tr>
                <td>Live Alphanet Sync</td>
                <td>
                  Genesis-to-tip sync (<code>14,769,798</code> momentums) +
                  3-way local hash check vs <code>go-zenon</code> &amp;{' '}
                  <code>zenon-rs</code>
                </td>
                <td className={styles.mono}>
                  2,096,937 3-way · 1,752/1,752 tip · 0 diffs
                </td>
                <td>
                  <span className="znn-chip znn-chip-ok">PASS</span>
                </td>
              </tr>
              <tr>
                <td>Bend 2.0.40 + Lean 4.34.0</td>
                <td>
                  11 formal protocol suites, witnessed mutants, Go{' '}
                  <code>-tags bendrules</code> traces, and compile-time{' '}
                  <code>-overlay</code> faults
                </td>
                <td className={styles.mono}>
                  163 laws · 1,709 proofs · 196 mutants · 48 faults
                </td>
                <td>
                  <span className="znn-chip znn-chip-ok">ALL PROOFS CHECK</span>
                </td>
              </tr>
              <tr>
                <td>Go Coverage-Guided Fuzzing</td>
                <td>
                  12 <code>testing.F</code> targets across codecs, crypto,
                  verifier, all 12 contracts × 32 spork masks, P2P &amp; RPC
                </td>
                <td className={styles.mono}>52.67M+ execs · 0 crashes</td>
                <td>
                  <span className="znn-chip znn-chip-ok">PASS</span>
                </td>
              </tr>
              <tr>
                <td>6-Node Mixed Adversarial Fuzzing</td>
                <td>
                  10 phases in 2-way (3 Go + 3 v1) &amp; unbroken 3-way (2 Go +
                  2 v1 + 2 Rust): sporks, ABI fuzz, SIGKILL, 3v3 reorgs
                </td>
                <td className={styles.mono}>
                  10/10 phases · 0 findings · 0 splits
                </td>
                <td>
                  <span className="znn-chip znn-chip-ok">PASS</span>
                </td>
              </tr>
            </tbody>
          </table>
        </section>
      </main>
    </Layout>
  );
}
