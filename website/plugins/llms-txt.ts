import fs from 'node:fs/promises';
import path from 'node:path';
import {DEFAULT_PARSE_FRONT_MATTER} from '@docusaurus/utils';
import type {LoadContext, ParseFrontMatter, Plugin} from '@docusaurus/types';

export interface SectionSpec {
  heading: string;
  items: string[];
}

export interface SpecChapterMeta {
  id: string;
  title: string;
  description: string;
}

/** A Markdown source file that `@docusaurus/plugin-content-docs` would load. */
export interface SourceFile {
  /** POSIX path relative to the content root with the extension removed. */
  id: string;
  /** Absolute path on disk, keeping the real `.md` / `.mdx` extension. */
  filePath: string;
}

/**
 * Docusaurus content visibility (production semantics):
 * - `draft`: not built at all, so it must never reach any LLM artifact.
 * - `unlisted`: built and reachable by direct URL, but kept out of every
 *   index, sidebar, sitemap and aggregated listing.
 */
export type PageVisibility = 'public' | 'unlisted' | 'draft';

export interface SourcePage extends SourceFile {
  visibility: PageVisibility;
  frontMatter: Record<string, unknown>;
  /** Markdown body without front matter, LF line endings, trimmed. */
  body: string;
}

interface ParsedDoc {
  id: string;
  routeBase: string;
  title: string;
  description: string;
  body: string;
  htmlUrl: string;
  mdUrl: string;
  relMdPath: string;
}

export const DOC_SECTIONS: SectionSpec[] = [
  {
    heading: 'Overview',
    items: ['intro'],
  },
  {
    heading: 'Getting Started',
    items: [
      'getting-started/installation',
      'getting-started/running-a-node',
      'getting-started/pillar-validator',
    ],
  },
  {
    heading: 'Architecture',
    items: [
      'architecture/package-dag',
      'architecture/storage-and-pipeline',
      'architecture/concurrency-and-ownership',
      'architecture/p2p-sporks-and-consensus',
    ],
  },
  {
    heading: 'Reference',
    items: [
      'reference/json-rpc-api',
      'reference/embedded-contracts',
      'reference/cli-and-config',
    ],
  },
  {
    heading: 'Developers',
    items: ['developers/go-zenon-v1-vs-zenon-rs-architecture'],
  },
  {
    heading: 'Verification & Testing',
    items: [
      'verification/bend-formal-verification',
      'verification/mixed-testnet-fuzzing',
    ],
  },
];

export const SPEC_CHAPTERS: SpecChapterMeta[] = [
  {
    id: '01-PERFORMANCE-FORENSICS',
    title: '01 — Performance Forensics: go-zenon vs zenon-rs & Path to 5×–10× Sync',
    description:
      'Forensic comparison of go-zenon vs zenon-rs storage, sync, allocation, and compaction bottlenecks, establishing the 5x-10x multi-core speedup roadmap.',
  },
  {
    id: '02-ARCHITECTURE-AND-SECURITY',
    title: '02 — Ground-Up Architecture, Multi-Threaded Sync, Hand-Rolled Crypto & Consensus Seam',
    description:
      'Clean-room L0-L9 acyclic package DAG, 4-stage parallel sync pipeline, lock/goroutine hierarchy, security invariants, and Narwhal & Tusk consensus upgrade seam.',
  },
  {
    id: '03-CRYPTO-TYPES-AND-ENCODINGS',
    title: '03 — Hand-Rolled Consensus Cryptography, Core Types, Wire Codecs & Storage Keys',
    description:
      'Bit-level specification for SHA3-256, Keccak-256, RIPEMD-160, Ed25519, secp256k1, BIP-340 Schnorr, Bech32/Bech32m, Protobuf, RLP, Zenon ABI, and VersionedStore key prefixes.',
  },
  {
    id: '04-CONSENSUS-POW-AND-CHAIN',
    title: '04 — Consensus Engine, GoRandV1 PRNG, PoW, Dynamic Plasma & Chain Management',
    description:
      'Exact GoRandV1 607-tap PRNG, Fisher-Yates Pillar election schedules, PoW difficulty & Dynamic Plasma formulas, delegation indexing, and ChainCache rollback.',
  },
  {
    id: '05-VERIFIER-AND-VM',
    title: '05 — Block Verifier, Deterministic VM Supervisor & Error Precedence',
    description:
      'Strict momentum and account-block verification ordering, embedded contract dispatch, undo-checkpoint rollback, and historical Alphanet enforcement height gates.',
  },
  {
    id: '06-EMBEDDED-CONTRACTS-CORE',
    title: '06 — Core Embedded Contracts (Plasma, Pillar, Token, Sentinel, Swap, Stake)',
    description:
      'Byte-level storage schemas, ABI methods, reward formulas, and historical quirks for Plasma, Pillar, Token, Sentinel, Swap, and Stake contracts.',
  },
  {
    id: '07-EMBEDDED-CONTRACTS-EXTENDED',
    title: '07 — Extended Embedded Contracts (Accelerator, Spork, HTLC, PTLC, Bridge, Liquidity)',
    description:
      'Complete contract state machines, guardian multisig/ECDSA rules, and spork-gated upgrades for Accelerator, Spork, HTLC, PTLC, Bridge, and Liquidity.',
  },
  {
    id: '08-NETWORK-SYNC-PILLAR-RPC-CLI',
    title: '08 — P2P Networking, Sync Protocol, Pillar Producer, JSON-RPC/WS, CLI & libznn',
    description:
      'Dual-stack DevP2P/RLPx + libp2p transport switching, sync & reorg protocol, Pillar producer loop, 15 JSON-RPC namespaces, CLI flags, config.json, and libznn C-ABI.',
  },
  {
    id: '09-BEND-FORMAL-VERIFICATION',
    title: '09 — Bend 2.0.40 + Lean 4.34.0 Formal Verification Architecture',
    description:
      'Six-step formal verification pipeline across 11 protocol suites: 163 universal laws, 1,709 proofs/lemmas, 196 witnessed mutants, Go differential traces, and 48 overlay faults.',
  },
  {
    id: '10-CLEAN-ROOM-REWRITE-PLAYBOOK',
    title: '10 — Clean-Room Rewrite Playbook, Phased Work Packages & Engineering Loops',
    description:
      'Clean-room Chinese Wall methodology, 8 build phases (Phase 0-7), 24 work packages (WP-0.1 to WP-7.3), exit gates, and verification discipline used to build go-zenon-v1.',
  },
];

/**
 * Reads a `draft` / `unlisted` front matter flag exactly as Docusaurus'
 * `ContentVisibilitySchema` (`Joi.boolean()`) does: real YAML booleans, or the
 * strings "true" / "false" in any letter case. Docusaurus rejects every other
 * value (`yes`, `1`, `null`, an empty value, ...) and fails the build, so we
 * refuse to guess too rather than risk publishing a page meant to be hidden.
 */
function readVisibilityFlag(
  frontMatter: Record<string, unknown>,
  field: 'draft' | 'unlisted',
  filePath: string,
): boolean {
  const value = frontMatter[field];
  if (value === undefined) {
    return false;
  }
  if (typeof value === 'boolean') {
    return value;
  }
  if (typeof value === 'string') {
    const lowered = value.toLowerCase();
    if (lowered === 'true') {
      return true;
    }
    if (lowered === 'false') {
      return false;
    }
  }
  throw new Error(
    `[llms-txt] ${filePath}: front matter "${field}" must be a boolean, got ${JSON.stringify(value)}`,
  );
}

export function resolveVisibility(
  frontMatter: Record<string, unknown>,
  filePath: string,
): PageVisibility {
  const draft = readVisibilityFlag(frontMatter, 'draft', filePath);
  const unlisted = readVisibilityFlag(frontMatter, 'unlisted', filePath);
  if (draft && unlisted) {
    // Docusaurus rejects this combination (frontMatter.draftAndUnlistedError).
    throw new Error(
      `[llms-txt] ${filePath}: a page cannot be both "draft" and "unlisted"`,
    );
  }
  if (draft) {
    return 'draft';
  }
  return unlisted ? 'unlisted' : 'public';
}

/**
 * Parses a page with the site's configured `markdown.parseFrontMatter`
 * (gray-matter + js-yaml by default) — the same parser Docusaurus uses to
 * decide whether the HTML page is a draft — so the LLM artifacts can never
 * disagree with the HTML build about what is published.
 */
export async function readSourcePage(
  file: SourceFile,
  parseFrontMatter: ParseFrontMatter = DEFAULT_PARSE_FRONT_MATTER,
): Promise<SourcePage> {
  const fileContent = await fs.readFile(file.filePath, 'utf8');
  const parsed = await parseFrontMatter({
    filePath: file.filePath,
    fileContent,
    defaultParseFrontMatter: DEFAULT_PARSE_FRONT_MATTER,
  });
  const frontMatter: Record<string, unknown> = parsed.frontMatter ?? {};
  return {
    ...file,
    visibility: resolveVisibility(frontMatter, file.filePath),
    frontMatter,
    body: parsed.content.replace(/\r\n/g, '\n').trim(),
  };
}

/** Matches Docusaurus' `JoiFrontMatterString` coercion for title/description. */
function frontMatterString(value: unknown): string | undefined {
  if (typeof value === 'string') {
    return value;
  }
  if (typeof value === 'number' || value instanceof Date) {
    return value.toString();
  }
  return undefined;
}

/**
 * Converts Docusaurus admonition blocks (:::tip, :::warning, :::info, :::note,
 * :::caution, :::danger) into clean standard Markdown blockquotes while leaving
 * fenced code blocks untouched.
 */
function convertAdmonitions(markdown: string): string {
  const lines = markdown.split('\n');
  const out: string[] = [];
  let inFence = false;
  let fenceChar = '';
  let inAdmonition = false;
  let admonitionHeaderPending = false;
  let admonitionLabel = '';

  for (const line of lines) {
    const fenceMatch = line.match(/^\s*(```+|~~~+)/);
    if (fenceMatch) {
      const marker = fenceMatch[1][0];
      if (!inFence) {
        inFence = true;
        fenceChar = marker;
      } else if (marker === fenceChar) {
        inFence = false;
        fenceChar = '';
      }
      out.push(inAdmonition ? `> ${line}` : line);
      continue;
    }

    if (!inFence) {
      const openMatch = line.match(
        /^:::(tip|info|note|warning|caution|danger)(?:\s+(.*))?$/i,
      );
      if (openMatch && !inAdmonition) {
        inAdmonition = true;
        const kind = openMatch[1].toUpperCase();
        const customTitle = openMatch[2]?.trim();
        admonitionLabel = customTitle ? `${kind} — ${customTitle}` : kind;
        admonitionHeaderPending = true;
        continue;
      }
      if (inAdmonition && line.trim() === ':::') {
        inAdmonition = false;
        admonitionHeaderPending = false;
        continue;
      }
    }

    if (inAdmonition) {
      if (admonitionHeaderPending) {
        if (line.trim() === '') {
          continue;
        }
        out.push(`> **${admonitionLabel}:** ${line}`);
        admonitionHeaderPending = false;
      } else if (line.trim() === '') {
        out.push('>');
      } else {
        out.push(`> ${line}`);
      }
    } else {
      out.push(line);
    }
  }

  return out.join('\n').trim();
}

/**
 * Rewrites internal doc/spec links (./foo, ../bar/baz, /docs/..., /spec/...)
 * into absolute .md URLs outside fenced code blocks so LLM clients navigating
 * raw Markdown stay in clean Markdown instead of fetching HTML pages.
 */
function rewriteInternalLinks(
  markdown: string,
  routeBase: string,
  docId: string,
  siteBaseUrl: string,
  knownDocs: Set<string>,
  knownSpecs: Set<string>,
): string {
  const docDir = path.posix.dirname(docId);
  const lines = markdown.split('\n');
  const out: string[] = [];
  let inFence = false;
  let fenceChar = '';

  for (const line of lines) {
    const fenceMatch = line.match(/^\s*(```+|~~~+)/);
    if (fenceMatch) {
      const marker = fenceMatch[1][0];
      if (!inFence) {
        inFence = true;
        fenceChar = marker;
      } else if (marker === fenceChar) {
        inFence = false;
        fenceChar = '';
      }
      out.push(line);
      continue;
    }

    if (inFence) {
      out.push(line);
      continue;
    }

    const rewritten = line.replace(
      /(\[[^\]]+\]\()([^)\s]+)(\))/g,
      (full, prefix: string, href: string, suffix: string) => {
        if (
          href.startsWith('http://') ||
          href.startsWith('https://') ||
          href.startsWith('mailto:') ||
          href.startsWith('#')
        ) {
          return full;
        }
        const [rawPath, hashPart] = href.split('#');
        const anchor = hashPart ? `#${hashPart}` : '';

        if (rawPath.startsWith('/docs/')) {
          const cid = rawPath.slice('/docs/'.length).replace(/\.mdx?$/, '');
          if (knownDocs.has(cid)) {
            return `${prefix}${siteBaseUrl}/docs/${cid}.md${anchor}${suffix}`;
          }
          return full;
        }
        if (rawPath.startsWith('/spec/')) {
          const cid = rawPath.slice('/spec/'.length).replace(/\.mdx?$/, '');
          if (knownSpecs.has(cid)) {
            return `${prefix}${siteBaseUrl}/spec/${cid}.md${anchor}${suffix}`;
          }
          return full;
        }
        if (rawPath.startsWith('./') || rawPath.startsWith('../')) {
          const joined = path.posix.normalize(
            docDir === '.' ? rawPath : path.posix.join(docDir, rawPath),
          );
          const cid = joined.replace(/\.mdx?$/, '');
          const lookup = routeBase === 'spec' ? knownSpecs : knownDocs;
          if (cid && lookup.has(cid)) {
            return `${prefix}${siteBaseUrl}/${routeBase}/${cid}.md${anchor}${suffix}`;
          }
        }
        return full;
      },
    );
    out.push(rewritten);
  }

  return out.join('\n');
}

const MARKDOWN_EXT_RE = /\.mdx?$/;

/**
 * Rejects a page id that is not a plain relative POSIX path. Ids are built
 * from on-disk names joined with `/`, so every segment must be a real name:
 * never empty, `.` or `..`, and never containing `\` — a legal filename
 * character on Linux/macOS that is a path separator on Windows, so
 * `x\..\..\evil.md` could otherwise turn into `..` segments that walk out of
 * the output directory.
 */
export function assertSafePageId(id: string, filePath: string): void {
  const unsafe = id
    .split('/')
    .some(
      (segment) =>
        segment === '' ||
        segment === '.' ||
        segment === '..' ||
        segment.includes('\\') ||
        segment.includes('\0'),
    );
  if (unsafe) {
    throw new Error(
      `[llms-txt] ${filePath}: unsafe page id ${JSON.stringify(id)}; file and directory names must not contain "\\" or be "." / ".."`,
    );
  }
}

/**
 * Lists the Markdown sources `@docusaurus/plugin-content-docs` loads with its
 * default `include: ['**\/*.{md,mdx}']` and `exclude: GlobExcludeDefault`:
 * - `.md` / `.mdx` only, matched case-sensitively like globby;
 * - no file or directory whose name starts with `_` (partials, `__tests__`);
 * - no file or directory whose name starts with `.` (globby `dot: false`).
 *
 * A `.md` and a `.mdx` file may share an id here: whether that is an error
 * depends on which of them is published, so it is checked after visibility
 * filtering (see `assertNoMirrorCollisions`).
 */
export async function listMarkdownFiles(root: string): Promise<SourceFile[]> {
  const files: SourceFile[] = [];
  async function walk(dir: string, segments: string[]): Promise<void> {
    const entries = await fs.readdir(dir, {withFileTypes: true});
    for (const entry of entries) {
      if (entry.name.startsWith('_') || entry.name.startsWith('.')) {
        continue;
      }
      const full = path.join(dir, entry.name);
      if (entry.isDirectory()) {
        await walk(full, [...segments, entry.name]);
      } else if (entry.isFile() && MARKDOWN_EXT_RE.test(entry.name)) {
        // Joined from the raw names (never by rewriting `\` to `/`), then
        // validated so a backslash can never become a path separator.
        const id = [...segments, entry.name.replace(MARKDOWN_EXT_RE, '')].join('/');
        assertSafePageId(id, full);
        files.push({id, filePath: full});
      }
    }
  }
  await walk(root, []);
  const compare = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0);
  files.sort((a, b) => compare(a.id, b.id) || compare(a.filePath, b.filePath));
  return files;
}

/**
 * Resolves where the `.md` mirror of page `id` is written and refuses any
 * destination outside `<outDir>/<routeBase>/`. Discovery already rejects
 * unsafe ids; this is the last check before anything touches the disk.
 */
export function resolveMirrorPath(
  outDir: string,
  routeBase: string,
  id: string,
): string {
  const targetRoot = path.resolve(outDir, routeBase);
  const dest = path.resolve(targetRoot, `${id}.md`);
  const rel = path.relative(targetRoot, dest);
  if (
    rel === '' ||
    rel === '..' ||
    rel.startsWith(`..${path.sep}`) ||
    path.isAbsolute(rel)
  ) {
    throw new Error(
      `[llms-txt] Refusing to write the mirror of page id ${JSON.stringify(id)} outside ${targetRoot}`,
    );
  }
  return dest;
}

/**
 * Fails when two pages that will be emitted (i.e. are not drafts) map to the
 * same `.md` mirror, e.g. a published `foo.md` next to a published
 * `foo.mdx`. A draft never claims a mirror path, so it cannot collide.
 */
export function assertNoMirrorCollisions(
  pages: SourcePage[],
  outDir: string,
  routeBase: string,
): void {
  const seen = new Map<string, SourcePage>();
  for (const page of pages) {
    if (page.visibility === 'draft') {
      continue;
    }
    const dest = resolveMirrorPath(outDir, routeBase, page.id);
    const prior = seen.get(dest);
    if (prior) {
      throw new Error(
        `[llms-txt] ${prior.filePath} and ${page.filePath} would both be published as ${dest}`,
      );
    }
    seen.set(dest, page);
  }
}

/**
 * Labels the chapter span ("spec/01–10") from the numeric prefixes of the
 * listed chapter ids, or plain "spec/" when an id has no numeric prefix.
 */
export function specRangeLabel(ids: string[]): string {
  const numbered = ids.map((id) => {
    const match = path.posix.basename(id).match(/^(\d+)-/);
    return match ? {label: match[1], value: Number(match[1])} : undefined;
  });
  if (numbered.length === 0 || numbered.some((n) => n === undefined)) {
    return 'spec/';
  }
  const chapters = numbered as Array<{label: string; value: number}>;
  const first = chapters.reduce((a, b) => (b.value < a.value ? b : a));
  const last = chapters.reduce((a, b) => (b.value > a.value ? b : a));
  return first.value === last.value
    ? `spec/${first.label}`
    : `spec/${first.label}–${last.label}`;
}

async function loadSourcePages(
  root: string,
  parseFrontMatter: ParseFrontMatter,
): Promise<SourcePage[]> {
  const pages: SourcePage[] = [];
  for (const file of await listMarkdownFiles(root)) {
    pages.push(await readSourcePage(file, parseFrontMatter));
  }
  return pages;
}

export default function llmsTxtPlugin(context: LoadContext): Plugin<void> {
  return {
    name: 'go-zenon-v1-llms-txt',

    async postBuild({outDir, siteConfig}) {
      const docsRoot = path.join(context.siteDir, 'docs');
      const specRoot = path.resolve(context.siteDir, '..', 'spec');
      const origin = siteConfig.url.replace(/\/+$/, '');
      const basePath = siteConfig.baseUrl.replace(/\/+$/, '');
      const siteBaseUrl = `${origin}${basePath}`;

      const parseFrontMatter =
        siteConfig.markdown?.parseFrontMatter ?? DEFAULT_PARSE_FRONT_MATTER;

      const docPages = await loadSourcePages(docsRoot, parseFrontMatter);
      const specPages = await loadSourcePages(specRoot, parseFrontMatter);

      // Drafts are dropped here and never reach a mirror, an index, a corpus or
      // the link-rewrite sets. Unlisted pages keep their standalone `.md`
      // mirror (Docusaurus serves them by direct URL) but are never listed.
      const mirroredDocs = docPages.filter((p) => p.visibility !== 'draft');
      const mirroredSpecs = specPages.filter((p) => p.visibility !== 'draft');
      const knownDocs = new Set(mirroredDocs.map((p) => p.id));
      const knownSpecs = new Set(mirroredSpecs.map((p) => p.id));
      const publicDocIds = mirroredDocs
        .filter((p) => p.visibility === 'public')
        .map((p) => p.id);
      const publicDocIdSet = new Set(publicDocIds);
      const publicSpecIds = mirroredSpecs
        .filter((p) => p.visibility === 'public')
        .map((p) => p.id);
      const publicSpecIdSet = new Set(publicSpecIds);
      const discoveredDocIdSet = new Set(docPages.map((p) => p.id));

      const curatedDocIds = new Set(DOC_SECTIONS.flatMap((s) => s.items));
      for (const id of curatedDocIds) {
        if (!discoveredDocIdSet.has(id)) {
          throw new Error(
            `[llms-txt] Sidebar doc '${id}' not found under ${docsRoot}`,
          );
        }
      }
      const additionalDocIds = publicDocIds.filter((id) => !curatedDocIds.has(id));
      const effectiveDocSections: SectionSpec[] = [
        ...DOC_SECTIONS,
        {heading: 'Additional Documentation', items: additionalDocIds},
      ]
        .map((s) => ({
          heading: s.heading,
          items: s.items.filter((id) => publicDocIdSet.has(id)),
        }))
        .filter((s) => s.items.length > 0);
      const listedDocCount = effectiveDocSections.reduce(
        (n, s) => n + s.items.length,
        0,
      );

      const specMetaById = new Map(SPEC_CHAPTERS.map((c) => [c.id, c]));
      const orderedSpecIds = [
        ...SPEC_CHAPTERS.map((c) => c.id).filter((id) => publicSpecIdSet.has(id)),
        ...publicSpecIds.filter((id) => !specMetaById.has(id)),
      ];

      // Everything that describes the spec corpus is derived from the public
      // chapter list: with no public chapter there is no llms-spec.txt and no
      // spec section or link anywhere.
      const specCount = orderedSpecIds.length;
      const hasSpec = specCount > 0;
      const specRange = specRangeLabel(orderedSpecIds);
      const specCorpusUrl = `${siteBaseUrl}/llms-spec.txt`;

      // Validate every destination before the first write.
      assertNoMirrorCollisions(docPages, outDir, 'docs');
      assertNoMirrorCollisions(specPages, outDir, 'spec');

      async function loadAndEmit(
        page: SourcePage,
        routeBase: 'docs' | 'spec',
        fallbackTitle?: string,
        fallbackDesc?: string,
      ): Promise<ParsedDoc> {
        const {id, frontMatter, body} = page;
        const h1Match = body.match(/^#\s+(.+)$/m);
        const title =
          frontMatterString(frontMatter.title) ||
          fallbackTitle ||
          (h1Match ? h1Match[1].replace(/`/g, '').trim() : id);
        const description =
          frontMatterString(frontMatter.description) || fallbackDesc || '';
        const cleanBody = rewriteInternalLinks(
          convertAdmonitions(body),
          routeBase,
          id,
          siteBaseUrl,
          knownDocs,
          knownSpecs,
        );
        const htmlUrl = `${siteBaseUrl}/${routeBase}/${id}`;
        const mdUrl = `${siteBaseUrl}/${routeBase}/${id}.md`;
        const relMdPath = path.join(routeBase, `${id}.md`);

        const outMdFile = resolveMirrorPath(outDir, routeBase, id);
        await fs.mkdir(path.dirname(outMdFile), {recursive: true});
        const pageHeader = [
          '<!--',
          `Source: ${htmlUrl}`,
          `Markdown: ${mdUrl}`,
          `LLM Index: ${siteBaseUrl}/llms.txt`,
          `Full Corpus: ${siteBaseUrl}/llms-full.txt`,
          ...(hasSpec ? [`Spec Corpus: ${specCorpusUrl}`] : []),
          '-->',
          '',
        ].join('\n');
        await fs.writeFile(outMdFile, `${pageHeader}${cleanBody}\n`, 'utf8');

        return {
          id,
          routeBase,
          title,
          description,
          body: cleanBody,
          htmlUrl,
          mdUrl,
          relMdPath,
        };
      }

      const parsedDocs = new Map<string, ParsedDoc>();
      for (const page of mirroredDocs) {
        parsedDocs.set(page.id, await loadAndEmit(page, 'docs'));
      }

      const parsedSpecs = new Map<string, ParsedDoc>();
      for (const page of mirroredSpecs) {
        const meta = specMetaById.get(page.id);
        parsedSpecs.set(
          page.id,
          await loadAndEmit(page, 'spec', meta?.title, meta?.description),
        );
      }

      const totalPages = listedDocCount + specCount;
      const specHeading = `Clean-Room Validator Rewrite Specification (${specRange})`;

      // 1. Build spec-compliant /llms.txt (https://llmstxt.org/)
      const llmsLines: string[] = [
        `# ${siteConfig.title}`,
        '',
        hasSpec
          ? `> ${siteConfig.tagline} This documentation site exposes clean per-page Markdown mirrors (\`<page-url>.md\`), a standalone Clean-Room Validator Specification corpus (\`llms-spec.txt\`), and a complete single-file corpus (\`llms-full.txt\`) for AI coding agents, RAG pipelines, and direct LLM ingestion.`
          : `> ${siteConfig.tagline} This documentation site exposes clean per-page Markdown mirrors (\`<page-url>.md\`) and a complete single-file corpus (\`llms-full.txt\`) for AI coding agents, RAG pipelines, and direct LLM ingestion.`,
        '',
        '## Full Documentation Corpora',
        '',
        ...(hasSpec
          ? [
              `- [Complete Documentation + Spec (Single-File Markdown)](${siteBaseUrl}/llms-full.txt): All ${totalPages} pages (${listedDocCount} guides/references + ${specCount} clean-room validator spec chapters) concatenated in clean Markdown.`,
              `- [Clean-Room Validator Specification Only (${specRange})](${specCorpusUrl}): Standalone single-file Markdown corpus of the complete ${specCount}-chapter specification used to rewrite go-zenon-v1 from scratch.`,
            ]
          : [
              `- [Complete Documentation (Single-File Markdown)](${siteBaseUrl}/llms-full.txt): All ${listedDocCount} guide/reference pages concatenated in clean Markdown.`,
            ]),
        `- [Documentation Home (HTML)](${siteBaseUrl}/): Interactive site styled after Syrius.`,
        '',
      ];

      for (const section of effectiveDocSections) {
        llmsLines.push(`## ${section.heading}`, '');
        for (const id of section.items) {
          const doc = parsedDocs.get(id)!;
          const descSuffix = doc.description ? `: ${doc.description}` : '';
          llmsLines.push(`- [${doc.title}](${doc.mdUrl})${descSuffix}`);
        }
        llmsLines.push('');
      }

      if (hasSpec) {
        llmsLines.push(`## ${specHeading}`, '');
        for (const id of orderedSpecIds) {
          const spec = parsedSpecs.get(id)!;
          const descSuffix = spec.description ? `: ${spec.description}` : '';
          llmsLines.push(`- [${spec.title}](${spec.mdUrl})${descSuffix}`);
        }
        llmsLines.push('');
      }

      llmsLines.push(
        '## Optional',
        '',
        '- [GitHub Repository (zenon-network/go-zenon)](https://github.com/zenon-network/go-zenon/tree/main): Full Go 1.26 source code, Pebble v2 storage engine, 11 Bend 2.0.40 formal proof suites, and mixed-validator fuzzer.',
        '- [Repository README.md](https://raw.githubusercontent.com/zenon-network/go-zenon/main/README.md): Quickstart, verification matrix, CLI flags, and architecture summary.',
        '- [Goroutine & Lock Ownership Ledger (OWNERSHIP.tsv)](https://raw.githubusercontent.com/zenon-network/go-zenon/main/OWNERSHIP.tsv): Machine-readable goroutine owner, shutdown path, and lock rank registry.',
        '',
      );

      await fs.writeFile(
        path.join(outDir, 'llms.txt'),
        llmsLines.join('\n'),
        'utf8',
      );

      // 2. Build standalone /llms-spec.txt (every public spec chapter); it is
      //    not emitted at all when no chapter is public.
      if (hasSpec) {
        const specLines: string[] = [
          `# ${siteConfig.title} — ${specHeading}`,
          '',
          `> Complete ${specCount}-chapter specification used to implement go-zenon-v1 from scratch with 100% Alphanet consensus parity.`,
          `> Canonical Site: ${siteBaseUrl}/spec/${orderedSpecIds[0]}`,
          `> LLM Index: ${siteBaseUrl}/llms.txt`,
          `> Full Corpus (Docs + Spec): ${siteBaseUrl}/llms-full.txt`,
          `> Repository: https://github.com/zenon-network/go-zenon/tree/main/spec`,
          '',
          '## Chapters',
          '',
        ];

        orderedSpecIds.forEach((id, idx) => {
          const spec = parsedSpecs.get(id)!;
          specLines.push(
            `${idx + 1}. [${spec.title}](${spec.mdUrl}) — ${spec.description}`,
          );
        });
        specLines.push('');

        for (const id of orderedSpecIds) {
          const spec = parsedSpecs.get(id)!;
          specLines.push(
            '---',
            '',
            `<!-- Spec Chapter: ${spec.id} | Source: ${spec.htmlUrl} | Markdown: ${spec.mdUrl} -->`,
            '',
            spec.body,
            '',
          );
        }

        await fs.writeFile(
          path.join(outDir, 'llms-spec.txt'),
          specLines.join('\n'),
          'utf8',
        );
      }

      // 3. Build complete single-file /llms-full.txt (every listed doc + every
      //    public spec chapter)
      const fullLines: string[] = [
        hasSpec
          ? `# ${siteConfig.title} — Complete Documentation & Specification Corpus`
          : `# ${siteConfig.title} — Complete Documentation Corpus`,
        '',
        `> ${siteConfig.tagline}`,
        `> Canonical Site: ${siteBaseUrl}/`,
        `> LLM Index: ${siteBaseUrl}/llms.txt`,
        ...(hasSpec ? [`> Spec-Only Corpus: ${specCorpusUrl}`] : []),
        `> Repository: https://github.com/zenon-network/go-zenon/tree/main`,
        '',
        '## Table of Contents',
        '',
      ];

      let pageNum = 0;
      for (const section of effectiveDocSections) {
        fullLines.push(`### ${section.heading}`);
        for (const id of section.items) {
          const doc = parsedDocs.get(id)!;
          pageNum += 1;
          fullLines.push(
            `${pageNum}. [${doc.title}](${doc.mdUrl}) — ${doc.description}`,
          );
        }
        fullLines.push('');
      }

      if (hasSpec) {
        fullLines.push(`### ${specHeading}`);
        for (const id of orderedSpecIds) {
          const spec = parsedSpecs.get(id)!;
          pageNum += 1;
          fullLines.push(
            `${pageNum}. [${spec.title}](${spec.mdUrl}) — ${spec.description}`,
          );
        }
        fullLines.push('');
      }

      for (const section of effectiveDocSections) {
        for (const id of section.items) {
          const doc = parsedDocs.get(id)!;
          fullLines.push(
            '---',
            '',
            `<!-- Section: ${section.heading} | Source: ${doc.htmlUrl} | Markdown: ${doc.mdUrl} -->`,
            '',
            doc.body,
            '',
          );
        }
      }

      for (const id of orderedSpecIds) {
        const spec = parsedSpecs.get(id)!;
        fullLines.push(
          '---',
          '',
          `<!-- Section: Clean-Room Rewrite Spec | Source: ${spec.htmlUrl} | Markdown: ${spec.mdUrl} -->`,
          '',
          spec.body,
          '',
        );
      }

      await fs.writeFile(
        path.join(outDir, 'llms-full.txt'),
        fullLines.join('\n'),
        'utf8',
      );
    },
  };
}
