#!/bin/sh
set -eu
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
export HOME="$work/home" PI_CODING_AGENT_DIR="$work/pi"
mkdir -p "$HOME"
test "$(pi-autoresearch --version)" = '1.7.0'
printf '%s\n' '{"id":"probe","type":"get_commands"}' |
  pi-autoresearch --mode rpc > commands.jsonl
python3 - <<'PY'
import json
from pathlib import Path
root = Path('/opt/crabbox/pi-autoresearch/node_modules/pi-autoresearch')
assert json.loads((root / 'package.json').read_text())['version'] == '2.0.0'
responses = [json.loads(line) for line in Path('commands.jsonl').read_text().splitlines()]
response, = [r for r in responses if r.get('id') == 'probe' and r.get('success')]
commands = {c['name']: c['sourceInfo']['path'] for c in response['data']['commands']}
assert commands['autoresearch'] == str(root / 'extensions/pi-autoresearch/index.ts'), commands
for name in ('autoresearch-create', 'autoresearch-finalize', 'autoresearch-hooks'):
    assert commands[f'skill:{name}'] == str(root / 'skills' / name / 'SKILL.md'), commands
assert not Path('.auto').exists(), 'command registry smoke unexpectedly created an experiment'
PY
printf '%s\n' 'Pi 1.7.0 / pi-autoresearch 2.0.0: extension and three skills registered'
