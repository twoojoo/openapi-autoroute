import { defineConfig } from 'vitepress'

// GitHub Pages serves a project under its name. Another host: DOCS_BASE=/
const base = process.env.DOCS_BASE ?? '/openapi-autoroute/'
const site = 'https://twoojoo.github.io/openapi-autoroute/'
const repo = 'https://github.com/twoojoo/openapi-autoroute'

export default defineConfig({
  base,
  lang: 'en',
  title: 'openapi-autoroute',
  description: 'Your services describe their API. Your gateway follows: routes, authentication and rate limits from OpenAPI documents, for Kubernetes Gateway API.',
  cleanUrls: true,
  lastUpdated: true,
  srcExclude: ['README.md'],
  sitemap: { hostname: site },
  head: [
    ['link', { rel: 'icon', type: 'image/svg+xml', href: `${base}logo.svg` }],
    ['meta', { name: 'theme-color', content: '#0f766e' }],
    ['meta', { property: 'og:type', content: 'website' }],
    ['meta', { property: 'og:site_name', content: 'openapi-autoroute' }],
  ],
  transformPageData(page) {
    const path = page.relativePath.replace(/(^|\/)index\.md$/, '$1').replace(/\.md$/, '')
    page.frontmatter.head ??= []
    page.frontmatter.head.push(
      ['link', { rel: 'canonical', href: site + path }],
      ['meta', { property: 'og:title', content: page.title || 'openapi-autoroute' }],
      ['meta', { property: 'og:description', content: page.description }],
    )
  },
  markdown: { theme: { light: 'github-light', dark: 'github-dark' } },
  themeConfig: {
    logo: '/logo.svg',
    nav: [
      { text: 'Guide', link: '/guide/what-it-is', activeMatch: '^/(guide|publish)/' },
      { text: 'Authentication', link: '/auth/', activeMatch: '^/auth/' },
      { text: 'Rate limits', link: '/limits/', activeMatch: '^/limits/' },
      { text: 'Operate', link: '/operate/install', activeMatch: '^/operate/' },
      { text: 'Reference', link: '/reference/configuration', activeMatch: '^/reference/' },
      { text: 'Examples', link: '/examples' },
    ],
    sidebar: [
      {
        text: 'Introduction',
        items: [
          { text: 'What it is', link: '/guide/what-it-is' },
          { text: 'Quick start', link: '/guide/quick-start' },
          { text: 'Protect an endpoint', link: '/guide/protect-an-endpoint' },
          { text: 'How it works', link: '/guide/how-it-works' },
        ],
      },
      {
        text: 'Publish endpoints',
        items: [
          { text: 'Mark operations', link: '/publish/mark-operations' },
          { text: 'Framework recipes', link: '/publish/frameworks' },
          { text: 'Connect services', link: '/publish/connect-services' },
          { text: 'Parameters and private paths', link: '/publish/parameters' },
          { text: 'Paths outside the document', link: '/publish/extra-paths' },
          { text: 'Remove endpoints', link: '/publish/removals' },
          { text: 'Replace a prefix route', link: '/publish/replace-a-prefix' },
        ],
      },
      {
        text: 'Authentication',
        items: [
          { text: 'Overview', link: '/auth/' },
          { text: 'JWT', link: '/auth/jwt' },
          { text: 'API keys', link: '/auth/api-keys' },
          { text: 'External service', link: '/auth/external' },
          { text: 'OIDC login', link: '/auth/oidc' },
          { text: 'Basic', link: '/auth/basic' },
          { text: 'Platform rules', link: '/auth/rules' },
          { text: 'CORS', link: '/auth/cors' },
        ],
      },
      {
        text: 'Rate limits',
        items: [
          { text: 'Profiles', link: '/limits/' },
          { text: 'Redis and failures', link: '/limits/redis' },
        ],
      },
      {
        text: 'Operate',
        items: [
          { text: 'Install and upgrade', link: '/operate/install' },
          { text: 'Rolling updates', link: '/operate/rollouts' },
          { text: 'Monitoring', link: '/operate/monitoring' },
          { text: 'Troubleshooting', link: '/operate/troubleshooting' },
          { text: 'Performance', link: '/operate/performance' },
        ],
      },
      {
        text: 'Reference',
        items: [
          { text: 'Configuration', link: '/reference/configuration' },
          { text: 'Document fields', link: '/reference/document' },
          { text: 'Command line', link: '/reference/cli' },
          { text: 'Helm values', link: '/reference/helm' },
          { text: 'Kubernetes objects', link: '/reference/objects' },
          { text: 'Security model', link: '/reference/security' },
          { text: 'Compatibility and limits', link: '/reference/limits' },
        ],
      },
      { text: 'Examples', items: [{ text: 'Complete configurations', link: '/examples' }] },
    ],
    outline: { level: [2, 3] },
    search: { provider: 'local' },
    socialLinks: [{ icon: 'github', link: repo }],
    editLink: { pattern: `${repo}/edit/main/docs/:path`, text: 'Edit this page' },
    footer: { message: 'Released under the Apache 2.0 license.' },
  },
})
