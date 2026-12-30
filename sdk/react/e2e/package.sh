#!/usr/bin/env bash
# 发布前检查：打包，在仓库外的空工程里用 npm 安装，再从那里跑类型、服务端渲染和全部端到端测试。
set -euo pipefail
cd "$(dirname "$0")/.."
here=$PWD
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

pnpm pack --pack-destination "$work" >/dev/null
tar -tzf "$work"/*.tgz | sort
mkdir "$work/app"
cp -R demo e2e playwright.config.ts vite.demo.config.ts "$work/app/"
cd "$work/app"
# 演示和测试改为从包名导入，外部工程里没有 src。
sed -i.bak -e "s#'../src/index.ts'#'@luminyra/parley-react'#" \
  -e "s#'../src/styles.css'#'@luminyra/parley-react/styles.css'#" demo/main.tsx
sed -i.bak "s#'../../src/electron.ts'#'@luminyra/parley-react/electron'#" demo/electron/main.ts
if grep -rn "src/" demo --include='*.ts' --include='*.tsx'; then exit 1; fi

echo '{"private":true,"type":"module"}' > package.json
version() { node -p "require('$here/package.json').devDependencies['$1']"; }
packages=()
for name in react react-dom @types/react @types/node typescript vite @vitejs/plugin-react electron @playwright/test; do
  packages+=("$name@$(version "$name")")
done
npm install --no-audit --no-fund --loglevel=error "$work"/*.tgz "${packages[@]}"

cat > check.tsx <<'TS'
import { ticketRefresher, VoiceCall, type VoiceState } from '@luminyra/parley-react'
export { watchMediaDevices, setAudioOutput } from '@luminyra/parley-react/media'
import { guardMicrophone } from '@luminyra/parley-react/electron'
import '@luminyra/parley-react/styles.css'
export const good = <VoiceCall getTicket={ticketRefresher('/t')} onStateChange={(s) => s.phase satisfies VoiceState['phase']} />
// @ts-expect-error 必须给 getTicket
export const bad = <VoiceCall />
// @ts-expect-error 必须给 origin
export const guard = () => guardMicrophone({} as Electron.Session, {})
TS
for resolution in bundler nodenext; do
  module=esnext
  [[ $resolution == bundler ]] || module=nodenext
  npx tsc --ignoreConfig --noEmit --strict --skipLibCheck --jsx react-jsx --target es2022 \
    --lib es2023,dom,dom.iterable --types react --module "$module" --moduleResolution "$resolution" check.tsx
  echo "类型通过：$resolution"
done

cat > ssr.mjs <<'JS'
import { ticketRefresher, VoiceCall } from '@luminyra/parley-react'
import { watchMediaDevices, setAudioOutput } from '@luminyra/parley-react/media'
if (typeof watchMediaDevices !== 'function' || typeof setAudioOutput !== 'function') throw Error('media')
import { createElement } from 'react'
import { renderToString } from 'react-dom/server'
const html = renderToString(createElement(VoiceCall, { getTicket: ticketRefresher('/t') }))
if (!html.includes('准备加入')) throw Error(html)
console.log('服务端渲染通过')
JS
node ssr.mjs

npx vite build -c vite.demo.config.ts --logLevel warn
grep -q 'parley-call' demo-dist/assets/*.css
PARLEY_ROOT="$here/../.." npx playwright test
