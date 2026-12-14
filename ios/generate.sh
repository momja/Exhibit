#!/bin/sh
set -eu
cd "$(dirname "$0")"
test "$(xcodegen --version)" = "Version: 2.44.1" || {
  echo 'Install XcodeGen 2.44.1 to regenerate the project.' >&2
  exit 1
}
exec xcodegen generate --spec project.yml
