#!/usr/bin/env bash
# Check the public export table without executing a cross-compiled library.
set -euo pipefail

library=$1
abi=$2
case "$library" in
  *.dylib) names=$(nm -gUj "$library" | sed 's/^_//') ;;
  *.so|*.dll)
    if command -v llvm-objdump >/dev/null; then
      dump=llvm-objdump
    else
      dump=objdump
    fi
    if [[ "$library" == *.so ]]; then
      names=$("$dump" -T "$library" | awk '!/\*UND\*/ {print $NF}')
    else
      names=$("$dump" -p "$library" | awk '{print $NF}')
    fi ;;
  *) echo "Unknown library format $library" >&2; exit 1 ;;
esac

if ! grep -Fxq cliproxy_plugin_init <<<"$names"; then
  echo "Missing v1 entry in $library" >&2
  exit 1
fi
actual=v1
if grep -Fxq cliproxy_plugin_init_v2 <<<"$names"; then
  actual=dual
fi
if [[ "$actual" != "$abi" ]]; then
  echo "$library exports $actual, expected $abi" >&2
  exit 1
fi
echo "$library exports verified ($abi)"
