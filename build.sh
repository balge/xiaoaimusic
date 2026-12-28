#!/bin/sh
set -eu
mkdir -p .work
npm ci --ignore-scripts
npm --prefix web ci
npm run build
go test ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o .work/xiaoaimusic .
docker build --provenance=false --platform linux/amd64 -t xiaoaimusic:0.1.6 .
