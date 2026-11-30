#!/usr/bin/env bash
set -euo pipefail

package=$1 package_sha=$2 lockfile=$3 lockfile_sha=$4 destination=$5 version=$6
printf '%s  %s\n' "$package_sha" "$package" | sha256sum --check --status
printf '%s  %s\n' "$lockfile_sha" "$lockfile" | sha256sum --check --status

# Both files are reviewed inputs. Install into an empty package directory.
mkdir -p "$destination"
test -z "$(ls -A -- "$destination")"
tar -xzf "$package" --strip-components=1 --no-same-owner --no-same-permissions -C "$destination"
install -m 0644 "$lockfile" "$destination/pnpm-lock.yaml"
cd "$destination"
test -f dist/index.html
test -f server-dist/index.js
node -e 'const p = require("./package.json"); if (p.name !== "@orchael/desktopctl" || p.version !== process.argv[1] || p.main !== "server-dist/index.js") process.exit(1)' "$version"

# npm only bootstraps the pinned pnpm CLI from the public registry.
unset NODE_AUTH_TOKEN NPM_TOKEN
export NPM_CONFIG_USERCONFIG=/dev/null NPM_CONFIG_REGISTRY=https://registry.npmjs.org
npm exec --yes --package=pnpm@10.27.0 -- pnpm install --prod --frozen-lockfile --ignore-scripts --registry=https://registry.npmjs.org
