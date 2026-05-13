#!/usr/bin/env bash

# SwiftBar plugin: live tether traffic indicator
# Filename "tether.1s.sh" tells SwiftBar to refresh every 1 second.
# Install: symlink into ~/Library/Application Support/SwiftBar/Plugins/

DUR="/Volumes/xxx/src/me/droid/mac/"

# DIR="$(cd "$(dirname "$0")/.." && pwd)"

exec "${DUR}/tether-top" -s

