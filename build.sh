#!/bin/sh
set -eu
mkdir -p .work
version=$(node -p 'require("./package.json").version')
npm ci --ignore-scripts
npm --prefix web ci
npm run build
go test ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o .work/xiaoaimusic .
docker build --provenance=false --platform linux/amd64 \
  --label "org.opencontainers.image.source=https://github.com/${GITHUB_REPOSITORY:-balge/xiaoaimusic}" \
  --label "org.opencontainers.image.version=$version" \
  --label "org.opencontainers.image.revision=${GITHUB_SHA:-$(git rev-parse HEAD 2>/dev/null || echo unknown)}" \
  -t "xiaoaimusic:$version" .
