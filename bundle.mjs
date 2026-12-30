import { build } from 'esbuild'
import {
  copyFileSync,
  cpSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  writeFileSync,
  unlinkSync,
} from 'node:fs'
import { fileURLToPath } from 'node:url'
import { join } from 'node:path'
// Deliver the same files on Linux, macOS and Windows. No native dependencies
// are copied. The target host supplies Node and its built-in SQLite.
const base = fileURLToPath(new URL('.', import.meta.url))
const to = join(base, 'release')
mkdirSync(to, { recursive: true })
for (const name of [
  'pmc',
  'claim',
  'routines',
  'engine',
  'handoff',
  'dispatch',
  'store',
  'conversation',
  'review',
  'sessions',
  'link',
  'incident',
  'coverage',
  'turn-end',
  'stop',
])
  copyFileSync(join(base, name + '.mjs'), join(to, name + '.mjs'))
await build({
  absWorkingDir: base,
  entryPoints: ['server.mjs'],
  bundle: true,
  outfile: 'release/server.mjs',
  platform: 'node',
  target: 'node24',
  format: 'esm',
  external: [
    './store.mjs',
    './dispatch.mjs',
    './review.mjs',
    './conversation.mjs',
    './engine.mjs',
    './handoff.mjs',
    './sessions.mjs',
    './link.mjs',
    './coverage.mjs',
    './stop.mjs',
  ],
  banner: {
    js: "import {createRequire as _requirePMC} from 'node:module';const require=_requirePMC(import.meta.url);",
  },
})
cpSync(join(base, 'dist'), join(to, 'dist'), { recursive: true })
// Only prune obsolete Vite bundles, never the user's database or settings.
for (const name of readdirSync(join(to, 'dist/assets'))) {
  if (/^index-[A-Za-z0-9_-]+\.(css|js)$/.test(name) && !existsSync(join(base, 'dist/assets', name)))
    unlinkSync(join(to, 'dist/assets', name))
}
for (const file of [
  'DECISIONS.md',
  'README.md',
  'manager-check.md',
  'START-HERE.md',
  'runners.example.json',
  'events.example.json',
]) {
  copyFileSync(join(base, file), join(to, file))
}
const notice = ['hono', '@hono/node-server', 'react', 'react-dom', 'scheduler', 'lucide-react']
  .map((n) => {
    const dir = join(base, 'node_modules', n)
    return (
      n +
      ' ' +
      JSON.parse(readFileSync(join(dir, 'package.json'), 'utf8')).version +
      '\n\n' +
      readFileSync(join(dir, 'LICENSE'), 'utf8')
    )
  })
  .join('\n\n')
writeFileSync(join(to, 'THIRD-PARTY.txt'), notice)
console.log('运行包 release/ 已生成')
