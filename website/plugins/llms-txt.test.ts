/**
 * Tests for the llms.txt / llms-full.txt / llms-spec.txt / `.md` mirror
 * generator (LUP-228, #85): draft, unlisted and `_`-prefixed partial pages
 * must follow Docusaurus' publishing rules, and `.mdx` sources must load.
 *
 * Run: npm test  (Node ^22.18.0 || >=23.6.0, for unflagged TypeScript type
 * stripping; see `engines` in package.json)
 */
import assert from 'node:assert/strict';
import fs from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import {after, before, describe, test, type TestContext} from 'node:test';
import type {LoadContext, ParseFrontMatter, Plugin} from '@docusaurus/types';
import llmsTxtPlugin, {
  DOC_SECTIONS,
  SPEC_CHAPTERS,
  assertSafePageId,
  listMarkdownFiles,
  readSourcePage,
  resolveMirrorPath,
  resolveVisibility,
  specRangeLabel,
  type SourcePage,
} from './llms-txt.ts';

type PostBuildProps = Parameters<NonNullable<Plugin<void>['postBuild']>>[0];

const SITE_CONFIG = {
  title: 'Fixture Site',
  tagline: 'Fixture tagline.',
  url: 'https://example.test',
  baseUrl: '/site/',
};
const BASE = 'https://example.test/site';

async function writeFile(file: string, content: string): Promise<void> {
  await fs.mkdir(path.dirname(file), {recursive: true});
  await fs.writeFile(file, content, 'utf8');
}

function page(frontMatter: string[] | null, body: string): string {
  const fm = frontMatter ? `---\n${frontMatter.join('\n')}\n---\n\n` : '';
  return `${fm}${body}\n`;
}

async function listFiles(dir: string): Promise<string[]> {
  const out: string[] = [];
  async function walk(current: string): Promise<void> {
    for (const entry of await fs.readdir(current, {withFileTypes: true})) {
      const full = path.join(current, entry.name);
      if (entry.isDirectory()) {
        await walk(full);
      } else {
        out.push(path.relative(dir, full).split(path.sep).join('/'));
      }
    }
  }
  await walk(dir);
  return out.sort();
}

async function runPlugin(
  siteDir: string,
  outDir: string,
  siteConfigExtra: Record<string, unknown> = {},
): Promise<void> {
  const plugin = llmsTxtPlugin({siteDir} as unknown as LoadContext);
  await plugin.postBuild!({
    outDir,
    siteConfig: {...SITE_CONFIG, ...siteConfigExtra},
  } as unknown as PostBuildProps);
}

async function readOut(outDir: string, rel: string): Promise<string> {
  return fs.readFile(path.join(outDir, rel), 'utf8');
}

// ---------------------------------------------------------------------------
// Fixture: every curated DOC_SECTIONS / SPEC_CHAPTERS page plus edge cases.
// Every page that must never be published carries a SECRET_* marker; every
// unlisted page carries an UNLISTED_* marker.
// ---------------------------------------------------------------------------

const CURATED_DRAFT = 'verification/mixed-testnet-fuzzing';
// The only item of the "Developers" section: the whole section must vanish.
const CURATED_DRAFT_SOLE = 'developers/go-zenon-v1-vs-zenon-rs-architecture';
const CURATED_UNLISTED = 'reference/cli-and-config';
const SPEC_DRAFT = '05-VERIFIER-AND-VM';
const SPEC_UNLISTED = '06-EMBEDDED-CONTRACTS-CORE';

/** Public extra docs (not in DOC_SECTIONS) and their front matter/body. */
const PUBLIC_EXTRAS: Record<string, string> = {
  'extras/plain.md': page(null, '# Plain Page\n\nPUBLIC_PLAIN'),
  'extras/component.mdx': page(
    ['title: MDX Component Page', 'description: An MDX page'],
    "import Tabs from '@theme/Tabs';\n\n<Tabs>PUBLIC_MDX</Tabs>",
  ),
  'extras/draft-false.md': page(['draft: false'], 'PUBLIC_DRAFT_FALSE'),
  'extras/draft-false-quoted.md': page(['draft: "false"'], 'PUBLIC_DRAFT_FALSE_QUOTED'),
  'extras/draft-false-upper.md': page(["draft: 'FALSE'"], 'PUBLIC_DRAFT_FALSE_UPPER'),
  'extras/draft-note.md': page(
    ['draft_note: true', 'not_draft: true', 'Draft: true'],
    'PUBLIC_DRAFT_NOTE',
  ),
  'extras/draft-commented.md': page(
    ['# draft: true', 'title: Commented Draft Flag'],
    'PUBLIC_DRAFT_COMMENTED',
  ),
  'extras/draft-nested.md': page(['meta:', '  draft: true'], 'PUBLIC_DRAFT_NESTED'),
  'extras/draft-in-body.md': page(null, 'draft: true\n\nPUBLIC_DRAFT_IN_BODY'),
};

/** Draft docs: front matter variants Docusaurus treats as `draft: true`. */
const DRAFT_EXTRAS: Record<string, string> = {
  'extras/draft.md': page(['draft: true'], 'SECRET_DRAFT_PLAIN'),
  'extras/draft-upper.md': page(['draft: TRUE'], 'SECRET_DRAFT_UPPER'),
  'extras/draft-quoted.md': page(['draft: "True"'], 'SECRET_DRAFT_QUOTED'),
  'extras/draft-single-quoted.md': page(["draft: 'true'"], 'SECRET_DRAFT_SQUOTED'),
  'extras/draft-comment.md': page(['draft: true   # still WIP'], 'SECRET_DRAFT_COMMENT'),
  'extras/draft-spacing.md': page(['draft :   true  '], 'SECRET_DRAFT_SPACING'),
  'extras/draft-quoted-key.md': page(['"draft": true'], 'SECRET_DRAFT_QKEY'),
  'extras/draft-crlf.md': '---\r\ntitle: CRLF\r\ndraft: true\r\n---\r\n\r\nSECRET_DRAFT_CRLF\r\n',
  'extras/draft-bom.md': '﻿---\ndraft: true\n---\n\nSECRET_DRAFT_BOM\n',
  // Closing delimiter at EOF without a trailing newline (and no body).
  'extras/draft-eof.md': '---\ntitle: SECRET_DRAFT_EOF_TITLE\ndraft: true\n---',
  'extras/draft-next-line.md': '---\ndraft:\n  true\n---\n\nSECRET_DRAFT_NEXT_LINE\n',
  'extras/draft-open-space.md': '--- \ndraft: true\n---\n\nSECRET_DRAFT_OPEN_SPACE\n',
  'extras/draft-mdx.mdx': page(['draft: true'], '<b>SECRET_DRAFT_MDX</b>'),
};

const UNLISTED_EXTRAS: Record<string, string> = {
  'extras/unlisted.md': page(['unlisted: true'], '# Unlisted\n\nUNLISTED_PLAIN'),
  'extras/unlisted-mdx.mdx': page(['unlisted: "TRUE"'], '<b>UNLISTED_MDX</b>'),
};

/** Files Docusaurus never loads as docs. */
const NEVER_LOADED: Record<string, string> = {
  '_partial.md': 'SECRET_PARTIAL_ROOT',
  '_partials/secret.md': 'SECRET_PARTIAL_DIR',
  'extras/_snippet.mdx': 'SECRET_PARTIAL_NESTED',
  'extras/_nested/deep.md': 'SECRET_PARTIAL_NESTED_DIR',
  '__tests__/fixture.md': 'SECRET_TESTS_DIR',
  '.hidden/secret.md': 'SECRET_DOT_DIR',
  'extras/.dotfile.md': 'SECRET_DOT_FILE',
  'extras/UPPER.MD': 'SECRET_UPPER_EXT',
  'extras/notes.txt': 'SECRET_TXT',
};

const INTRO_BODY = [
  '# Intro',
  '',
  'PUBLIC_INTRO',
  '',
  '- [unlisted](./extras/unlisted.md)',
  '- [draft](./extras/draft.md)',
  '- [mdx](./extras/component.mdx)',
  '- [abs](/docs/extras/plain)',
  '- [partial](./_partial.md)',
].join('\n');

async function buildFixture(root: string): Promise<{siteDir: string; outDir: string}> {
  const siteDir = path.join(root, 'site');
  const docsDir = path.join(siteDir, 'docs');
  const specDir = path.join(root, 'spec');
  const outDir = path.join(root, 'out');

  for (const id of DOC_SECTIONS.flatMap((s) => s.items)) {
    let fm = [`title: Curated ${id}`, `description: Curated doc ${id}`];
    let marker = `CURATED[${id}]`;
    if (id === CURATED_DRAFT || id === CURATED_DRAFT_SOLE) {
      fm = [...fm, 'draft: true'];
      marker = `SECRET_CURATED_DRAFT[${id}]`;
    } else if (id === CURATED_UNLISTED) {
      fm = [...fm, 'unlisted: true'];
      marker = `UNLISTED_CURATED[${id}]`;
    }
    const body = id === 'intro' ? `${INTRO_BODY}\n\n${marker}` : `# ${id}\n\n${marker}`;
    await writeFile(path.join(docsDir, `${id}.md`), page(fm, body));
  }
  const extras = {...PUBLIC_EXTRAS, ...DRAFT_EXTRAS, ...UNLISTED_EXTRAS};
  for (const [rel, content] of Object.entries(extras)) {
    await writeFile(path.join(docsDir, rel), content);
  }
  for (const [rel, marker] of Object.entries(NEVER_LOADED)) {
    await writeFile(path.join(docsDir, rel), page(null, `# Secret\n\n${marker}`));
  }

  for (const {id} of SPEC_CHAPTERS) {
    let fm: string[] | null = null;
    let marker = `SPEC[${id}]`;
    if (id === SPEC_DRAFT) {
      fm = ['draft: true'];
      marker = 'SECRET_SPEC_DRAFT';
    } else if (id === SPEC_UNLISTED) {
      fm = ['unlisted: true'];
      marker = 'UNLISTED_SPEC';
    }
    await writeFile(path.join(specDir, `${id}.md`), page(fm, `# ${id}\n\n${marker}`));
  }
  await writeFile(
    path.join(specDir, '11-APPENDIX.mdx'),
    page(['title: 11 — Appendix', 'description: Extra chapter'], 'PUBLIC_SPEC_MDX'),
  );
  await writeFile(path.join(specDir, '_shared.md'), 'SECRET_SPEC_PARTIAL\n');
  await writeFile(
    path.join(specDir, 'drafts/12-WIP.md'),
    page(['draft: true'], 'SECRET_SPEC_DRAFT_NESTED'),
  );

  return {siteDir, outDir};
}

const stripExt = (rel: string) => rel.replace(/\.mdx?$/, '');

const escapeRe = (s: string) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');

/** Matches `url` or `url.md` as a whole URL (not a prefix of a longer path). */
function urlPattern(url: string): RegExp {
  return new RegExp(`${escapeRe(url)}(?:\\.md)?(?![\\w./-])`);
}

/** Matches `url` as the target of an llms.txt list entry. */
function indexEntryPattern(url: string): RegExp {
  return new RegExp(`^- \\[.*\\]\\(${escapeRe(url)}\\)`, 'm');
}

/** Chapter ids in llms-spec.txt, in order. */
function specChapterIds(spec: string): string[] {
  return [...spec.matchAll(/^<!-- Spec Chapter: (\S+) /gm)].map((m) => m[1]);
}

/** Every heading of `level` (`##`, `###`) must be followed by an entry. */
function assertNoEmptySections(text: string, level: string, name: string): void {
  const lines = text.split('\n');
  lines.forEach((line, i) => {
    if (!line.startsWith(`${level} `)) {
      return;
    }
    const next = lines.slice(i + 1).find((l) => l.trim() !== '');
    assert.match(next ?? '', /^(- \[|\d+\. \[)/, `${name}: empty section "${line}"`);
  });
}

const SKIP_ON_WINDOWS =
  process.platform === 'win32' ? '"\\" is a path separator on Windows' : false;

describe('llmsTxtPlugin postBuild on a fixture tree', () => {
  let tmp: string;
  let outDir: string;
  let outFiles: string[];
  let llms: string;
  let full: string;
  let spec: string;

  before(async () => {
    tmp = await fs.mkdtemp(path.join(os.tmpdir(), 'llms-txt-'));
    const fixture = await buildFixture(tmp);
    outDir = fixture.outDir;
    await runPlugin(fixture.siteDir, outDir);
    outFiles = await listFiles(outDir);
    llms = await readOut(outDir, 'llms.txt');
    full = await readOut(outDir, 'llms-full.txt');
    spec = await readOut(outDir, 'llms-spec.txt');
  });

  after(async () => {
    await fs.rm(tmp, {recursive: true, force: true});
  });

  test('emits exactly the expected artifacts and .md mirrors', () => {
    const curatedMirrored = DOC_SECTIONS.flatMap((s) => s.items).filter(
      (id) => id !== CURATED_DRAFT && id !== CURATED_DRAFT_SOLE,
    );
    const expected = [
      'llms.txt',
      'llms-full.txt',
      'llms-spec.txt',
      ...curatedMirrored.map((id) => `docs/${id}.md`),
      ...Object.keys(PUBLIC_EXTRAS).map((rel) => `docs/${stripExt(rel)}.md`),
      ...Object.keys(UNLISTED_EXTRAS).map((rel) => `docs/${stripExt(rel)}.md`),
      ...SPEC_CHAPTERS.filter((c) => c.id !== SPEC_DRAFT).map((c) => `spec/${c.id}.md`),
      'spec/11-APPENDIX.md',
    ].sort();
    assert.deepEqual(outFiles, expected);
  });

  test('draft, partial, hidden and non-Markdown content never reaches any artifact', async () => {
    for (const rel of outFiles) {
      const content = await readOut(outDir, rel);
      const leaked = content.match(/SECRET_[A-Z_]+/g);
      assert.equal(leaked, null, `${rel} leaks ${leaked?.join(', ')}`);
      // No artifact links to a draft page's URL (HTML or .md form).
      for (const draftUrl of [
        `${BASE}/docs/${CURATED_DRAFT}`,
        `${BASE}/docs/${CURATED_DRAFT_SOLE}`,
        ...Object.keys(DRAFT_EXTRAS).map((rel) => `${BASE}/docs/${stripExt(rel)}`),
        `${BASE}/spec/${SPEC_DRAFT}`,
      ]) {
        assert.doesNotMatch(content, urlPattern(draftUrl), `${rel} links ${draftUrl}`);
      }
      assert.ok(!content.includes(`${BASE}/spec/drafts/`), `${rel} links nested draft spec`);
      assert.ok(!content.includes(`${BASE}/docs/_`), `${rel} links a partial`);
      assert.ok(!content.includes(`${BASE}/spec/_`), `${rel} links a spec partial`);
    }
  });

  test('unlisted pages get a standalone mirror but stay out of every index and corpus', async () => {
    const unlistedDocIds = [CURATED_UNLISTED, ...Object.keys(UNLISTED_EXTRAS).map(stripExt)];
    for (const id of unlistedDocIds) {
      const mirror = await readOut(outDir, `docs/${id}.md`);
      assert.match(mirror, /UNLISTED_/);
      assert.ok(mirror.includes(`Source: ${BASE}/docs/${id}\n`));
      assert.ok(!llms.includes(`${BASE}/docs/${id}.md`), `llms.txt lists ${id}`);
      assert.ok(!full.includes(`Markdown: ${BASE}/docs/${id}.md -->`), `llms-full.txt embeds ${id}`);
      const tocLine = new RegExp(`^\\d+\\. \\[.*\\]\\(${BASE}/docs/${id}\\.md\\)`, 'm');
      assert.doesNotMatch(full, tocLine, `llms-full.txt TOC lists ${id}`);
    }
    const specMirror = await readOut(outDir, `spec/${SPEC_UNLISTED}.md`);
    assert.match(specMirror, /UNLISTED_SPEC/);
    for (const corpus of [llms, full, spec]) {
      assert.ok(!corpus.includes(`${BASE}/spec/${SPEC_UNLISTED}.md`));
      assert.doesNotMatch(corpus, /UNLISTED_[A-Z_]+/);
    }
  });

  test('llms.txt lists exactly the public pages, dropping emptied sections', () => {
    const listed = [...llms.matchAll(/^- \[[^\]]*\]\((https:\/\/example\.test\/site\/[^)]+)\)/gm)]
      .map((m) => m[1])
      .filter((url) => url.endsWith('.md'));
    const publicCurated = DOC_SECTIONS.flatMap((s) => s.items).filter(
      (id) => ![CURATED_DRAFT, CURATED_DRAFT_SOLE, CURATED_UNLISTED].includes(id),
    );
    const publicExtras = Object.keys(PUBLIC_EXTRAS).map(stripExt).sort();
    const publicSpecs = [
      ...SPEC_CHAPTERS.map((c) => c.id).filter((id) => id !== SPEC_DRAFT && id !== SPEC_UNLISTED),
      '11-APPENDIX',
    ];
    assert.deepEqual(listed, [
      ...publicCurated.map((id) => `${BASE}/docs/${id}.md`),
      ...publicExtras.map((id) => `${BASE}/docs/${id}.md`),
      ...publicSpecs.map((id) => `${BASE}/spec/${id}.md`),
    ]);

    assert.doesNotMatch(llms, /^## Developers$/m);
    assert.match(llms, /^## Additional Documentation$/m);
    assert.match(llms, /\[MDX Component Page\]\(https:\/\/example\.test\/site\/docs\/extras\/component\.md\): An MDX page/);
    assert.match(llms, /\[11 — Appendix\]\(https:\/\/example\.test\/site\/spec\/11-APPENDIX\.md\): Extra chapter/);
    const docs = publicCurated.length + publicExtras.length;
    assert.ok(
      llms.includes(
        `All ${docs + publicSpecs.length} pages (${docs} guides/references + ${publicSpecs.length} clean-room validator spec chapters)`,
      ),
    );
  });

  test('llms-full.txt and llms-spec.txt aggregate only public pages, in order', () => {
    for (const marker of ['PUBLIC_INTRO', 'PUBLIC_PLAIN', 'PUBLIC_MDX', 'PUBLIC_DRAFT_FALSE_QUOTED', 'PUBLIC_DRAFT_NOTE', 'PUBLIC_DRAFT_IN_BODY', 'PUBLIC_SPEC_MDX']) {
      assert.ok(full.includes(marker), `llms-full.txt is missing ${marker}`);
    }
    const specChapters = [...spec.matchAll(/^<!-- Spec Chapter: (\S+) /gm)].map((m) => m[1]);
    assert.deepEqual(specChapters, [
      ...SPEC_CHAPTERS.map((c) => c.id).filter((id) => id !== SPEC_DRAFT && id !== SPEC_UNLISTED),
      '11-APPENDIX',
    ]);
    assert.ok(spec.includes('PUBLIC_SPEC_MDX'));
    const fullSpecSections = [...full.matchAll(/^<!-- Section: Clean-Room Rewrite Spec \| Source: \S+\/spec\/(\S+) \|/gm)].map((m) => m[1]);
    assert.deepEqual(fullSpecSections, specChapters);
  });

  test('spec headings, count and canonical link follow the public chapters', () => {
    // 05 is a draft and 06 unlisted; 11-APPENDIX extends the range.
    assert.equal(specChapterIds(spec).length, 9);
    assert.ok(spec.startsWith('# Fixture Site — Clean-Room Validator Rewrite Specification (spec/01–11)\n\n> Complete 9-chapter specification '));
    assert.ok(spec.includes(`\n> Canonical Site: ${BASE}/spec/01-PERFORMANCE-FORENSICS\n`));
    assert.ok(llms.includes(`- [Clean-Room Validator Specification Only (spec/01–11)](${BASE}/llms-spec.txt): Standalone single-file Markdown corpus of the complete 9-chapter specification `));
    assert.match(llms, /^## Clean-Room Validator Rewrite Specification \(spec\/01–11\)$/m);
    assert.match(full, /^### Clean-Room Validator Rewrite Specification \(spec\/01–11\)$/m);
    assertNoEmptySections(llms, '##', 'llms.txt');
    assertNoEmptySections(full, '###', 'llms-full.txt');
  });

  test('.mdx sources are read with their real extension and mirrored as .md', async () => {
    const mirror = await readOut(outDir, 'docs/extras/component.md');
    assert.ok(mirror.includes(`Source: ${BASE}/docs/extras/component\n`));
    assert.ok(mirror.includes('<Tabs>PUBLIC_MDX</Tabs>'));
    assert.ok(!mirror.includes('title: MDX Component Page'), 'front matter leaked into body');
    const specMirror = await readOut(outDir, 'spec/11-APPENDIX.md');
    assert.ok(specMirror.includes('PUBLIC_SPEC_MDX'));
  });

  test('internal links rewrite to mirrors for public/unlisted pages only', async () => {
    const intro = await readOut(outDir, 'docs/intro.md');
    assert.ok(intro.includes(`[unlisted](${BASE}/docs/extras/unlisted.md)`));
    assert.ok(intro.includes(`[mdx](${BASE}/docs/extras/component.md)`));
    assert.ok(intro.includes(`[abs](${BASE}/docs/extras/plain.md)`));
    // Draft and partial targets have no mirror: links are left as authored.
    assert.ok(intro.includes('[draft](./extras/draft.md)'));
    assert.ok(intro.includes('[partial](./_partial.md)'));
  });
});

describe('listMarkdownFiles', () => {
  test('applies Docusaurus include/exclude rules and keeps real extensions', async (t) => {
    const tmp = await fs.mkdtemp(path.join(os.tmpdir(), 'llms-list-'));
    t.after(() => fs.rm(tmp, {recursive: true, force: true}));
    const files: Record<string, string> = {
      'a.md': '',
      'b.mdx': '',
      'nested/c.md': '',
      'nested/deeper/d.mdx': '',
      '_partial.md': '',
      '_partials/secret.md': '',
      'nested/_inner.mdx': '',
      'nested/_dir/e.md': '',
      '.hidden/f.md': '',
      '.g.md': '',
      'H.MD': '',
      'i.Mdx': '',
      'j.txt': '',
      'k.md.bak': '',
    };
    for (const [rel, content] of Object.entries(files)) {
      await writeFile(path.join(tmp, rel), content);
    }
    const listed = await listMarkdownFiles(tmp);
    assert.deepEqual(
      listed.map((f) => [f.id, path.relative(tmp, f.filePath).split(path.sep).join('/')]),
      [
        ['a', 'a.md'],
        ['b', 'b.mdx'],
        ['nested/c', 'nested/c.md'],
        ['nested/deeper/d', 'nested/deeper/d.mdx'],
      ],
    );
  });

  // Whether a shared id is an error depends on visibility, which is only known
  // after front matter parsing: see the postBuild collision tests below.
  test('lists both files of an id shared by .md and .mdx', async (t) => {
    const tmp = await fs.mkdtemp(path.join(os.tmpdir(), 'llms-dup-'));
    t.after(() => fs.rm(tmp, {recursive: true, force: true}));
    await writeFile(path.join(tmp, 'dup.mdx'), '');
    await writeFile(path.join(tmp, 'dup.md'), '');
    const listed = await listMarkdownFiles(tmp);
    assert.deepEqual(
      listed.map((f) => [f.id, path.basename(f.filePath)]),
      [
        ['dup', 'dup.md'],
        ['dup', 'dup.mdx'],
      ],
    );
  });

  test(
    'rejects backslashes in file or directory names (POSIX)',
    {skip: SKIP_ON_WINDOWS},
    async (t) => {
      for (const rel of ['x\\..\\..\\..\\pwned.md', 'y\\..\\..\\../pwned.md', 'a\\b.mdx']) {
        const tmp = await fs.mkdtemp(path.join(os.tmpdir(), 'llms-bslash-'));
        t.after(() => fs.rm(tmp, {recursive: true, force: true}));
        await writeFile(path.join(tmp, 'ok.md'), '');
        await writeFile(path.join(tmp, rel), '');
        await assert.rejects(listMarkdownFiles(tmp), /unsafe page id/, rel);
      }
    },
  );

  test('a backslash inside a skipped partial or dot name is ignored', {skip: SKIP_ON_WINDOWS}, async (t) => {
    const tmp = await fs.mkdtemp(path.join(os.tmpdir(), 'llms-bslash-skip-'));
    t.after(() => fs.rm(tmp, {recursive: true, force: true}));
    await writeFile(path.join(tmp, '_x\\..\\..\\p.md'), '');
    await writeFile(path.join(tmp, '..\\..\\p.md'), '');
    await writeFile(path.join(tmp, 'ok.md'), '');
    assert.deepEqual((await listMarkdownFiles(tmp)).map((f) => f.id), ['ok']);
  });
});

describe('mirror path safety', () => {
  test('assertSafePageId accepts plain relative ids only', () => {
    for (const id of ['intro', 'a/b', 'getting-started/running-a-node', '01-X', 'a..b', 'a/b.c']) {
      assert.doesNotThrow(() => assertSafePageId(id, 'f'), id);
    }
    for (const id of ['', 'a\\b', 'x\\..\\..\\pwned', '..', 'a/..', '../a', 'a/../b', './a', 'a//b', 'a/', '/a', 'a\0b']) {
      assert.throws(() => assertSafePageId(id, 'f'), /unsafe page id/, JSON.stringify(id));
    }
  });

  test('resolveMirrorPath keeps every mirror inside <outDir>/<routeBase>', () => {
    const out = path.join(os.tmpdir(), 'llms-out');
    assert.equal(resolveMirrorPath(out, 'docs', 'a/b'), path.join(out, 'docs', 'a', 'b.md'));
    assert.equal(resolveMirrorPath(out, 'spec', '01-X'), path.join(out, 'spec', '01-X.md'));
    for (const id of ['../x', 'a/../../x', '../spec/x', '../../../../etc/cron.d/x', '/etc/passwd']) {
      assert.throws(() => resolveMirrorPath(out, 'docs', id), /Refusing to write the mirror/, id);
    }
  });

  test(
    'postBuild never writes outside outDir for a "x\\..\\..\\..\\pwned.md" source',
    {skip: SKIP_ON_WINDOWS},
    async (t) => {
      const tmp = await fs.mkdtemp(path.join(os.tmpdir(), 'llms-escape-'));
      t.after(() => fs.rm(tmp, {recursive: true, force: true}));
      const {siteDir, outDir} = await buildFixture(tmp);
      // Before the fix: id "x/../../../pwned" -> <outDir>/docs/x/../../../pwned.md,
      // i.e. <tmp>/pwned.md, one level above outDir.
      const escapeTarget = path.join(outDir, 'docs', 'x', '..', '..', '..', 'pwned.md');
      assert.equal(path.relative(outDir, escapeTarget).split(path.sep)[0], '..');
      for (const [where, rel] of [
        ['docs', 'docs/x\\..\\..\\..\\pwned.md'],
        ['spec', 'x\\..\\..\\..\\pwned.md'],
      ] as const) {
        const evil = where === 'docs' ? path.join(siteDir, rel) : path.join(tmp, 'spec', rel);
        await writeFile(evil, page(['title: Pwned'], 'SECRET_ESCAPE'));
        try {
          await assert.rejects(runPlugin(siteDir, outDir), /unsafe page id/);
          await assert.rejects(fs.access(escapeTarget), `${where}: wrote ${escapeTarget}`);
          // Validation happens before the first write: nothing was emitted.
          await assert.rejects(fs.access(outDir), `${where}: outDir was written to`);
        } finally {
          await fs.rm(evil);
        }
      }
    },
  );
});

describe('specRangeLabel', () => {
  test('spans the lowest and highest chapter number', () => {
    assert.equal(specRangeLabel(SPEC_CHAPTERS.map((c) => c.id)), 'spec/01–10');
    assert.equal(specRangeLabel(['02-A', '03-B', '11-APPENDIX']), 'spec/02–11');
    assert.equal(specRangeLabel(['01-A', '10-B', '00-PREFACE']), 'spec/00–10');
    assert.equal(specRangeLabel(['07-A']), 'spec/07');
    assert.equal(specRangeLabel(['drafts/12-WIP', '03-B']), 'spec/03–12');
    assert.equal(specRangeLabel(['01-A', 'appendix']), 'spec/');
    assert.equal(specRangeLabel([]), 'spec/');
  });
});

describe('front matter visibility parsing (Docusaurus parity)', () => {
  const cases: Array<[string, string, 'public' | 'unlisted' | 'draft']> = [
    ['no front matter', '# Title\n\nbody\n', 'public'],
    ['empty front matter', '---\n---\nbody\n', 'public'],
    ['draft: true', '---\ndraft: true\n---\nbody\n', 'draft'],
    ['draft: True', '---\ndraft: True\n---\nbody\n', 'draft'],
    ['draft: TRUE', '---\ndraft: TRUE\n---\nbody\n', 'draft'],
    ['draft: "true"', '---\ndraft: "true"\n---\nbody\n', 'draft'],
    ["draft: 'tRuE'", "---\ndraft: 'tRuE'\n---\nbody\n", 'draft'],
    ['inline comment', '---\ndraft: true # wip\n---\nbody\n', 'draft'],
    ['extra whitespace', '---\n  \ndraft  :    true   \n---\nbody\n', 'draft'],
    ['CRLF', '---\r\ndraft: true\r\n---\r\nbody\r\n', 'draft'],
    ['BOM', '﻿---\ndraft: true\n---\nbody\n', 'draft'],
    ['closing --- at EOF', '---\ndraft: true\n---', 'draft'],
    ['value on next line', '---\ndraft:\n  true\n---\nbody\n', 'draft'],
    ['trailing space after opening ---', '--- \ndraft: true\n---\nbody\n', 'draft'],
    ['draft: false', '---\ndraft: false\n---\nbody\n', 'public'],
    ['draft: "false"', '---\ndraft: "false"\n---\nbody\n', 'public'],
    ['draft: False', '---\ndraft: False\n---\nbody\n', 'public'],
    ['draft_note: true', '---\ndraft_note: true\n---\nbody\n', 'public'],
    ['mydraft: true', '---\nmydraft: true\n---\nbody\n', 'public'],
    ['Draft: true (keys are case-sensitive)', '---\nDraft: true\n---\nbody\n', 'public'],
    ['commented-out draft', '---\n# draft: true\ntitle: x\n---\nbody\n', 'public'],
    ['comment says true, value false', '---\ndraft: false # was true\n---\nbody\n', 'public'],
    ['nested draft key', '---\nmeta:\n  draft: true\n---\nbody\n', 'public'],
    ['draft text in body only', 'draft: true\n\nbody\n', 'public'],
    ['not front matter (leading blank line)', '\n---\ndraft: true\n---\nbody\n', 'public'],
    ['not front matter (---- opener)', '----\ndraft: true\n----\nbody\n', 'public'],
    ['unlisted: true', '---\nunlisted: true\n---\nbody\n', 'unlisted'],
    ['unlisted: "TRUE"', '---\nunlisted: "TRUE"\n---\nbody\n', 'unlisted'],
    ['unlisted: false', '---\nunlisted: false\n---\nbody\n', 'public'],
    ['unlisted_note: true', '---\nunlisted_note: true\n---\nbody\n', 'public'],
  ];

  let tmp: string;
  before(async () => {
    tmp = await fs.mkdtemp(path.join(os.tmpdir(), 'llms-fm-'));
  });
  after(async () => {
    await fs.rm(tmp, {recursive: true, force: true});
  });

  cases.forEach(([name, content, expected], i) => {
    test(`${name} -> ${expected}`, async () => {
      const filePath = path.join(tmp, `case-${i}.md`);
      await writeFile(filePath, content);
      const parsed = await readSourcePage({id: `case-${i}`, filePath});
      assert.equal(parsed.visibility, expected);
      assert.ok(!parsed.body.includes('\r'), 'body keeps CR characters');
    });
  });

  test('body excludes front matter and is LF-normalized', async () => {
    const filePath = path.join(tmp, 'body.md');
    await writeFile(filePath, '---\r\ntitle: T\r\n---\r\n\r\n# H\r\n\r\nline\r\n');
    const parsed = await readSourcePage({id: 'body', filePath});
    assert.equal(parsed.body, '# H\n\nline');
    assert.equal(parsed.frontMatter.title, 'T');
  });

  const invalid: Array<[string, string]> = [
    ['draft: yes', '---\ndraft: yes\n---\n'],
    ['draft: 1', '---\ndraft: 1\n---\n'],
    ['draft: (empty)', '---\ndraft:\n---\n'],
    ['draft: " true"', '---\ndraft: " true"\n---\n'],
    ['unlisted: on', '---\nunlisted: on\n---\n'],
    ['draft and unlisted', '---\ndraft: true\nunlisted: true\n---\n'],
  ];
  for (const [name, content] of invalid) {
    test(`rejects ${name} like Docusaurus does`, async () => {
      const filePath = path.join(tmp, `invalid-${name.replace(/\W+/g, '_')}.md`);
      await writeFile(filePath, content);
      await assert.rejects(readSourcePage({id: 'x', filePath}), /\[llms-txt\]/);
    });
  }

  test('resolveVisibility accepts already-parsed booleans', () => {
    assert.equal(resolveVisibility({}, 'f'), 'public');
    assert.equal(resolveVisibility({draft: false, unlisted: false}, 'f'), 'public');
    assert.equal(resolveVisibility({draft: true}, 'f'), 'draft');
    assert.equal(resolveVisibility({unlisted: true}, 'f'), 'unlisted');
  });
});

describe('llmsTxtPlugin wiring', () => {
  let tmp: string;
  let siteDir: string;
  before(async () => {
    tmp = await fs.mkdtemp(path.join(os.tmpdir(), 'llms-wiring-'));
    ({siteDir} = await buildFixture(tmp));
  });
  after(async () => {
    await fs.rm(tmp, {recursive: true, force: true});
  });

  test("uses the site's markdown.parseFrontMatter (with the default parser available)", async () => {
    const outDir = path.join(tmp, 'out-custom');
    const seen: string[] = [];
    const parseFrontMatter: ParseFrontMatter = async (params) => {
      seen.push(params.filePath);
      const result = await params.defaultParseFrontMatter(params);
      if (params.filePath.endsWith(path.join('extras', 'plain.md'))) {
        return {...result, frontMatter: {...result.frontMatter, draft: true}};
      }
      return result;
    };
    await runPlugin(siteDir, outDir, {markdown: {parseFrontMatter}});
    assert.ok(seen.some((f) => f.endsWith('component.mdx')));
    await assert.rejects(fs.access(path.join(outDir, 'docs/extras/plain.md')));
    const llms = await readOut(outDir, 'llms.txt');
    assert.ok(!llms.includes('extras/plain'));
  });

  test('still rejects a DOC_SECTIONS entry with no source file', async () => {
    await fs.rm(path.join(siteDir, 'docs/intro.md'));
    try {
      await assert.rejects(
        runPlugin(siteDir, path.join(tmp, 'out-missing')),
        /Sidebar doc 'intro' not found/,
      );
    } finally {
      await writeFile(path.join(siteDir, 'docs/intro.md'), page(null, INTRO_BODY));
    }
  });

  test('fails the build on an uninterpretable draft flag instead of publishing', async () => {
    const bad = path.join(siteDir, 'docs/extras/bad-flag.md');
    await writeFile(bad, page(['draft: yes'], 'SECRET_BAD_FLAG'));
    try {
      await assert.rejects(
        runPlugin(siteDir, path.join(tmp, 'out-bad')),
        /"draft" must be a boolean/,
      );
    } finally {
      await fs.rm(bad);
    }
  });

  // Mirror collisions are checked after drafts are dropped: a draft never
  // claims a mirror path. (Docusaurus' own ensureNoDuplicateDocId still runs
  // first in a real build; this only governs what this plugin writes.)
  for (const draftExt of ['.mdx', '.md']) {
    const publicExt = draftExt === '.md' ? '.mdx' : '.md';
    test(`a draft ${draftExt} may share an id with a published ${publicExt}`, async () => {
      const base = path.join(siteDir, 'docs/extras/shared');
      await writeFile(`${base}${publicExt}`, page(['title: Shared Page'], 'PUBLIC_SHARED'));
      await writeFile(`${base}${draftExt}`, page(['draft: true'], 'SECRET_SHARED_DRAFT'));
      try {
        const outDir = path.join(tmp, `out-shared${draftExt.replace('.', '-')}`);
        await runPlugin(siteDir, outDir);
        const mirror = await readOut(outDir, 'docs/extras/shared.md');
        assert.ok(mirror.includes('PUBLIC_SHARED'));
        for (const rel of await listFiles(outDir)) {
          assert.ok(!(await readOut(outDir, rel)).includes('SECRET_SHARED_DRAFT'), rel);
        }
        const llms = await readOut(outDir, 'llms.txt');
        assert.equal(llms.split(`[Shared Page](${BASE}/docs/extras/shared.md)`).length - 1, 1);
      } finally {
        await fs.rm(`${base}.md`, {force: true});
        await fs.rm(`${base}.mdx`, {force: true});
      }
    });
  }

  for (const [label, mdxFrontMatter] of [
    ['public .md + public .mdx', null],
    ['public .md + unlisted .mdx', ['unlisted: true']],
  ] as const) {
    test(`rejects two emitted sources for one mirror path (${label})`, async () => {
      const base = path.join(siteDir, 'docs/extras/clash');
      await writeFile(`${base}.md`, page(null, 'PUBLIC_CLASH_MD'));
      await writeFile(`${base}.mdx`, page(mdxFrontMatter ? [...mdxFrontMatter] : null, 'CLASH_MDX'));
      try {
        const outDir = path.join(tmp, `out-clash-${mdxFrontMatter ? 'unlisted' : 'public'}`);
        await assert.rejects(runPlugin(siteDir, outDir), /clash\.md and .*clash\.mdx would both be published as/);
        await assert.rejects(fs.access(outDir), 'nothing may be written before the check');
      } finally {
        await fs.rm(`${base}.md`);
        await fs.rm(`${base}.mdx`);
      }
    });
  }
});

describe('spec corpus follows the public chapter set', () => {
  const FIRST = SPEC_CHAPTERS[0].id;
  const SECOND = SPEC_CHAPTERS[1].id;

  async function runSpecVariant(
    t: TestContext,
    setup: (specDir: string) => Promise<void>,
  ) {
    const tmp = await fs.mkdtemp(path.join(os.tmpdir(), 'llms-spec-'));
    t.after(() => fs.rm(tmp, {recursive: true, force: true}));
    const {siteDir, outDir} = await buildFixture(tmp);
    await setup(path.join(tmp, 'spec'));
    await runPlugin(siteDir, outDir);
    const files = await listFiles(outDir);
    const contents = new Map<string, string>();
    for (const rel of files) {
      contents.set(rel, await readOut(outDir, rel));
    }
    return {files, contents};
  }

  for (const flag of ['draft', 'unlisted'] as const) {
    test(`chapter 01 marked ${flag}: never advertised, the next public chapter becomes canonical`, async (t) => {
      const {files, contents} = await runSpecVariant(t, (specDir) =>
        writeFile(path.join(specDir, `${FIRST}.md`), page([`${flag}: true`], `# ${FIRST}\n\nHIDDEN_FIRST`)),
      );
      assert.equal(files.includes(`spec/${FIRST}.md`), flag === 'unlisted');
      for (const [rel, content] of contents) {
        if (rel === `spec/${FIRST}.md`) {
          continue; // its own unlisted mirror
        }
        assert.ok(!content.includes(FIRST), `${rel} mentions ${FIRST}`);
        assert.ok(!content.includes('HIDDEN_FIRST'), `${rel} leaks the hidden chapter`);
      }
      const llms = contents.get('llms.txt')!;
      const full = contents.get('llms-full.txt')!;
      const spec = contents.get('llms-spec.txt')!;
      const chapters = specChapterIds(spec);
      assert.equal(chapters[0], SECOND);
      assert.equal(chapters.length, 8); // 01, 05 (draft) and 06 (unlisted) out; 11 in
      assert.ok(spec.startsWith('# Fixture Site — Clean-Room Validator Rewrite Specification (spec/02–11)\n\n> Complete 8-chapter specification '));
      assert.ok(spec.includes(`\n> Canonical Site: ${BASE}/spec/${SECOND}\n`));
      assert.ok(llms.includes(`- [Clean-Room Validator Specification Only (spec/02–11)](${BASE}/llms-spec.txt): Standalone single-file Markdown corpus of the complete 8-chapter specification `));
      assert.match(llms, /^## Clean-Room Validator Rewrite Specification \(spec\/02–11\)$/m);
      assert.match(full, /^### Clean-Room Validator Rewrite Specification \(spec\/02–11\)$/m);
    });
  }

  test('no public chapter: no llms-spec.txt and no spec section or link anywhere', async (t) => {
    const hidden = [
      ...SPEC_CHAPTERS.map((c) => `${c.id}.md`),
      '11-APPENDIX.mdx',
    ].map((file, i) => ({file, flag: i % 2 === 0 ? 'unlisted' : 'draft'}));
    const {files, contents} = await runSpecVariant(t, async (specDir) => {
      for (const {file, flag} of hidden) {
        await writeFile(path.join(specDir, file), page([`${flag}: true`], `HIDDEN_SPEC[${file}]`));
      }
    });
    assert.ok(!files.includes('llms-spec.txt'), 'llms-spec.txt emitted with no public chapter');
    for (const {file, flag} of hidden) {
      assert.equal(files.includes(`spec/${stripExt(file)}.md`), flag === 'unlisted', file);
    }
    for (const [rel, content] of contents) {
      assert.ok(!content.includes('llms-spec.txt'), `${rel} links llms-spec.txt`);
      if (!rel.startsWith('spec/')) {
        assert.ok(!content.includes('HIDDEN_SPEC'), `${rel} embeds a hidden chapter`);
        assert.doesNotMatch(content, /\/spec\//, `${rel} links a spec page`);
        assert.doesNotMatch(content, /Specification|spec chapters/, `${rel} advertises a spec`);
      }
    }
    const llms = contents.get('llms.txt')!;
    const full = contents.get('llms-full.txt')!;
    const listedDocs = [...llms.matchAll(/^- \[[^\]]*\]\(https:\/\/example\.test\/site\/docs\/[^)]+\.md\)/gm)].length;
    assert.ok(llms.includes(`- [Complete Documentation (Single-File Markdown)](${BASE}/llms-full.txt): All ${listedDocs} guide/reference pages concatenated in clean Markdown.\n`));
    assert.ok(full.startsWith('# Fixture Site — Complete Documentation Corpus\n'));
    assertNoEmptySections(llms, '##', 'llms.txt');
    assertNoEmptySections(full, '###', 'llms-full.txt');
  });

  test('all ten curated chapters public: the original spec/01–10 wording', async (t) => {
    const {contents} = await runSpecVariant(t, async (specDir) => {
      for (const id of [SPEC_DRAFT, SPEC_UNLISTED]) {
        await writeFile(path.join(specDir, `${id}.md`), page(null, `# ${id}\n\nSPEC[${id}]`));
      }
      await fs.rm(path.join(specDir, '11-APPENDIX.mdx'));
    });
    const llms = contents.get('llms.txt')!;
    const full = contents.get('llms-full.txt')!;
    const spec = contents.get('llms-spec.txt')!;
    assert.deepEqual(specChapterIds(spec), SPEC_CHAPTERS.map((c) => c.id));
    assert.ok(llms.includes(`\n- [Clean-Room Validator Specification Only (spec/01–10)](${BASE}/llms-spec.txt): Standalone single-file Markdown corpus of the complete 10-chapter specification used to rewrite go-zenon-v1 from scratch.\n`));
    assert.ok(llms.includes('\n## Clean-Room Validator Rewrite Specification (spec/01–10)\n'));
    assert.ok(spec.startsWith([
      '# Fixture Site — Clean-Room Validator Rewrite Specification (spec/01–10)',
      '',
      '> Complete 10-chapter specification used to implement go-zenon-v1 from scratch with 100% Alphanet consensus parity.',
      `> Canonical Site: ${BASE}/spec/01-PERFORMANCE-FORENSICS`,
      `> LLM Index: ${BASE}/llms.txt`,
      '',
    ].join('\n')));
    assert.ok(full.startsWith('# Fixture Site — Complete Documentation & Specification Corpus\n'));
    assert.ok(full.includes(`\n> Spec-Only Corpus: ${BASE}/llms-spec.txt\n`));
    assert.ok(full.includes('\n### Clean-Room Validator Rewrite Specification (spec/01–10)\n'));
    assert.ok(contents.get('docs/intro.md')!.includes(`\nSpec Corpus: ${BASE}/llms-spec.txt\n`));
  });
});

// Visibility-aware on purpose: marking a real page `draft` or `unlisted` is a
// valid content change and must not fail CI. The strict, unconditional
// expectations live in the controlled fixture tests above.
describe('llmsTxtPlugin on the real website/docs + spec tree', () => {
  test('mirrors every non-draft page and lists exactly the public ones', async (t) => {
    const siteDir = path.resolve(import.meta.dirname, '..');
    const outDir = await fs.mkdtemp(path.join(os.tmpdir(), 'llms-real-'));
    t.after(() => fs.rm(outDir, {recursive: true, force: true}));
    await runPlugin(siteDir, outDir);
    const outFiles = await listFiles(outDir);
    const llms = await readOut(outDir, 'llms.txt');
    const full = await readOut(outDir, 'llms-full.txt');
    const spec = outFiles.includes('llms-spec.txt') ? await readOut(outDir, 'llms-spec.txt') : '';

    // One page per id: Docusaurus itself rejects an id shared by two files,
    // and the plugin rejects two emitted ones, so keep the emitted page if any.
    const load = async (root: string) => {
      const byId = new Map<string, SourcePage>();
      for (const file of await listMarkdownFiles(root)) {
        const p = await readSourcePage(file);
        const prior = byId.get(p.id);
        if (!prior || prior.visibility === 'draft') {
          byId.set(p.id, p);
        }
      }
      return [...byId.values()];
    };
    const sources = {
      docs: await load(path.join(siteDir, 'docs')),
      spec: await load(path.resolve(siteDir, '..', 'spec')),
    };

    // The curated metadata must keep naming real files, whatever their visibility.
    const docIds = new Set(sources.docs.map((p) => p.id));
    for (const id of DOC_SECTIONS.flatMap((s) => s.items)) {
      assert.ok(docIds.has(id), `DOC_SECTIONS names a missing doc: ${id}`);
    }
    const specById = new Map(sources.spec.map((p) => [p.id, p]));
    for (const {id} of SPEC_CHAPTERS) {
      assert.ok(specById.has(id), `SPEC_CHAPTERS names a missing chapter: ${id}`);
    }

    // Exactly the non-draft pages are mirrored.
    const expectedMirrors = (['docs', 'spec'] as const)
      .flatMap((routeBase) =>
        sources[routeBase]
          .filter((p) => p.visibility !== 'draft')
          .map((p) => `${routeBase}/${p.id}.md`),
      )
      .sort();
    assert.deepEqual(outFiles.filter((f) => f.endsWith('.md')), expectedMirrors);

    // Exactly the public pages are listed and embedded.
    for (const routeBase of ['docs', 'spec'] as const) {
      for (const p of sources[routeBase]) {
        const mdUrl = `${BASE}/${routeBase}/${p.id}.md`;
        const embedded = `| Markdown: ${mdUrl} -->`;
        const where = `${routeBase}/${p.id} (${p.visibility})`;
        if (p.visibility === 'public') {
          assert.match(llms, indexEntryPattern(mdUrl), `llms.txt misses ${where}`);
          assert.ok(full.includes(embedded), `llms-full.txt misses ${where}`);
        } else {
          assert.doesNotMatch(llms, indexEntryPattern(mdUrl), `llms.txt lists ${where}`);
          assert.ok(!full.includes(embedded), `llms-full.txt embeds ${where}`);
          assert.ok(!spec.includes(embedded), `llms-spec.txt embeds ${where}`);
        }
        if (p.visibility === 'draft') {
          for (const [name, text] of [['llms.txt', llms], ['llms-full.txt', full], ['llms-spec.txt', spec]]) {
            assert.ok(!text.includes(mdUrl), `${name} links draft ${where}`);
          }
        }
      }
    }

    // llms-spec.txt holds exactly the public chapters, curated order first,
    // and is not emitted at all when there is none.
    const publicSpecIds = sources.spec.filter((p) => p.visibility === 'public').map((p) => p.id);
    const curatedSpecIds = SPEC_CHAPTERS.map((c) => c.id);
    const expectedChapters = [
      ...curatedSpecIds.filter((id) => publicSpecIds.includes(id)),
      ...publicSpecIds.filter((id) => !curatedSpecIds.includes(id)),
    ];
    assert.equal(outFiles.includes('llms-spec.txt'), expectedChapters.length > 0);
    assert.deepEqual(specChapterIds(spec), expectedChapters);
    if (expectedChapters.length > 0) {
      assert.ok(spec.includes(`\n> Canonical Site: ${BASE}/spec/${expectedChapters[0]}\n`));
      assert.ok(spec.includes(`\n> Complete ${expectedChapters.length}-chapter specification `));
    }
    for (const {id, title} of SPEC_CHAPTERS) {
      const p = specById.get(id)!;
      if (p.visibility === 'public' && p.frontMatter.title === undefined) {
        assert.ok(llms.includes(`[${title}](${BASE}/spec/${id}.md)`), `llms.txt misses the title of ${id}`);
      }
    }
  });
});
