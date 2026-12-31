import {themes as prismThemes} from 'prism-react-renderer';
import type {Config} from '@docusaurus/types';
import type * as Preset from '@docusaurus/preset-classic';
import llmsTxtPlugin from './plugins/llms-txt';

const config: Config = {
  title: 'go-zenon-v1',
  tagline:
    'Clean-room modern-Go full node and Pillar validator for the Zenon Network of Momentum.',
  favicon: 'img/favicon.svg',

  url: 'https://zenon-network.github.io',
  baseUrl: '/go-zenon/',

  organizationName: 'zenon-network',
  projectName: 'go-zenon',

  onBrokenLinks: 'throw',
  onBrokenAnchors: 'warn',

  headTags: [
    {
      tagName: 'link',
      attributes: {
        rel: 'alternate',
        type: 'text/plain',
        title: 'LLM Documentation Index (llms.txt)',
        href: 'https://zenon-network.github.io/go-zenon/llms.txt',
      },
    },
    {
      tagName: 'link',
      attributes: {
        rel: 'alternate',
        type: 'text/plain',
        title: 'Clean-Room Validator Spec Corpus (llms-spec.txt)',
        href: 'https://zenon-network.github.io/go-zenon/llms-spec.txt',
      },
    },
    {
      tagName: 'link',
      attributes: {
        rel: 'alternate',
        type: 'text/plain',
        title: 'Full LLM Documentation Corpus (llms-full.txt)',
        href: 'https://zenon-network.github.io/go-zenon/llms-full.txt',
      },
    },
  ],

  markdown: {
    format: 'detect',
    mermaid: true,
    hooks: {
      onBrokenMarkdownLinks: 'throw',
    },
  },

  i18n: {
    defaultLocale: 'en',
    locales: ['en'],
  },

  stylesheets: [
    {
      href: 'https://fonts.googleapis.com/css2?family=JetBrains+Mono:wght@400;500;600;700&family=Space+Grotesk:wght@400;500;600;700&display=swap',
      type: 'text/css',
    },
  ],

  themes: ['@docusaurus/theme-mermaid'],

  plugins: [
    [
      '@docusaurus/plugin-content-docs',
      {
        id: 'spec',
        path: '../spec',
        routeBasePath: 'spec',
        sidebarPath: './sidebarsSpec.ts',
        numberPrefixParser: false,
        editUrl: 'https://github.com/zenon-network/go-zenon/tree/main/',
        showLastUpdateAuthor: false,
        showLastUpdateTime: false,
      },
    ],
    llmsTxtPlugin,
  ],

  presets: [
    [
      'classic',
      {
        docs: {
          sidebarPath: './sidebars.ts',
          editUrl: 'https://github.com/zenon-network/go-zenon/tree/main/website/',
          showLastUpdateAuthor: false,
          showLastUpdateTime: false,
        },
        blog: false,
        theme: {
          customCss: './src/css/custom.css',
        },
      } satisfies Preset.Options,
    ],
  ],

  themeConfig: {
    colorMode: {
      defaultMode: 'dark',
      disableSwitch: false,
      respectPrefersColorScheme: true,
    },
    navbar: {
      title: 'go-zenon-v1',
      logo: {
        alt: 'go-zenon-v1 mark',
        src: 'img/logo.svg',
        width: 28,
        height: 28,
      },
      items: [
        {
          type: 'docSidebar',
          sidebarId: 'docsSidebar',
          position: 'left',
          label: 'Docs',
        },
        {
          to: '/docs/architecture/package-dag',
          label: 'Architecture',
          position: 'left',
        },
        {
          to: '/docs/reference/json-rpc-api',
          label: 'RPC & Contracts',
          position: 'left',
        },
        {
          to: '/docs/developers/go-zenon-v1-vs-zenon-rs-architecture',
          label: 'Developers',
          position: 'left',
        },
        {
          type: 'docSidebar',
          sidebarId: 'specSidebar',
          docsPluginId: 'spec',
          position: 'left',
          label: 'Spec',
        },
        {
          to: '/docs/verification/bend-formal-verification',
          label: 'Verification',
          position: 'left',
        },
        {
          to: 'pathname:///llms.txt',
          label: 'llms.txt',
          position: 'right',
        },
        {
          href: 'https://github.com/zenon-network/go-zenon/tree/main',
          label: 'GitHub',
          position: 'right',
        },
      ],
    },
    footer: {
      style: 'dark',
      links: [
        {
          title: 'Documentation',
          items: [
            {label: 'Overview', to: '/docs/intro'},
            {label: 'Installation', to: '/docs/getting-started/installation'},
            {label: 'Running a Node', to: '/docs/getting-started/running-a-node'},
            {label: 'Pillar Validator', to: '/docs/getting-started/pillar-validator'},
          ],
        },
        {
          title: 'Architecture & Reference',
          items: [
            {label: 'Acyclic Package DAG', to: '/docs/architecture/package-dag'},
            {label: 'Pebble v2 & Sync Pipeline', to: '/docs/architecture/storage-and-pipeline'},
            {label: 'go-zenon-v1 vs zenon-rs (Perf Blueprint)', to: '/docs/developers/go-zenon-v1-vs-zenon-rs-architecture'},
            {label: 'Clean-Room Validator Spec (01–10)', to: '/spec/01-PERFORMANCE-FORENSICS'},
            {label: 'JSON-RPC & WebSocket API', to: '/docs/reference/json-rpc-api'},
            {label: 'Embedded Contracts', to: '/docs/reference/embedded-contracts'},
          ],
        },
        {
          title: 'Verification, LLM & Source',
          items: [
            {
              label: 'Bend 2.0.40 Proofs',
              to: '/docs/verification/bend-formal-verification',
            },
            {
              label: 'Mixed-Validator Fuzzing',
              to: '/docs/verification/mixed-testnet-fuzzing',
            },
            {
              label: 'llms.txt (LLM Index)',
              to: 'pathname:///llms.txt',
            },
            {
              label: 'llms-spec.txt (Spec 01–10)',
              to: 'pathname:///llms-spec.txt',
            },
            {
              label: 'llms-full.txt (Full Markdown)',
              to: 'pathname:///llms-full.txt',
            },
            {
              label: 'zenon-network/go-zenon',
              href: 'https://github.com/zenon-network/go-zenon/tree/main',
            },
            {
              label: 'Original go-zenon (v0.0.x)',
              href: 'https://github.com/zenon-network/go-zenon/tree/dev-0.0.x',
            },
          ],
        },
      ],
      copyright: `go-zenon-v1 · Clean-Room Modern-Go Network of Momentum Node · Release Candidate`,
    },
    prism: {
      theme: prismThemes.github,
      darkTheme: prismThemes.vsDark,
      additionalLanguages: ['go', 'bash', 'json', 'yaml', 'protobuf'],
    },
    mermaid: {
      theme: {light: 'neutral', dark: 'dark'},
    },
    tableOfContents: {
      minHeadingLevel: 2,
      maxHeadingLevel: 4,
    },
  } satisfies Preset.ThemeConfig,
};

export default config;
