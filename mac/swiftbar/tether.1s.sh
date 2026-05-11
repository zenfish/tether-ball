#!/usr/bin/env bash
# SwiftBar plugin: live tether traffic indicator
# Filename "tether.1s.sh" tells SwiftBar to refresh every 1 second.
# Install: symlink into ~/Library/Application Support/SwiftBar/Plugins/

DIR="$(cd "$(dirname "$0")/.." && pwd)"
exec "${DIR}/tether-top" -s
