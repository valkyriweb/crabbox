#!/bin/sh
set -eu
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
export HOME="$work/home" PI_CODING_AGENT_DIR="$work/pi"
mkdir -p "$HOME"
pi-autoresearch --version > pi-version.txt
printf '%s\n' '{"id":"probe","type":"get_commands"}' |
  pi-autoresearch --mode rpc > commands.jsonl
python3 - <<'PY'
import json
from pathlib import Path
base = Path('/opt/crabbox/pi-autoresearch')
pins = json.loads((base / 'package.json').read_text())['dependencies']
for package, want in pins.items():
    assert json.loads((base / 'node_modules' / package / 'package.json').read_text())['version'] == want
pi_version = pins['@earendil-works/pi-coding-agent']
extension_version = pins['pi-autoresearch']
assert Path('pi-version.txt').read_text().strip() == pi_version
root = base / 'node_modules/pi-autoresearch'
responses = [json.loads(line) for line in Path('commands.jsonl').read_text().splitlines()]
response, = [r for r in responses if r.get('id') == 'probe' and r.get('success')]
commands = {c['name']: c['sourceInfo']['path'] for c in response['data']['commands']}
assert commands['autoresearch'] == str(root / 'extensions/pi-autoresearch/index.ts'), commands
for name in ('autoresearch-create', 'autoresearch-finalize', 'autoresearch-hooks'):
    assert commands[f'skill:{name}'] == str(root / 'skills' / name / 'SKILL.md'), commands
assert not Path('.auto').exists(), 'command registry smoke unexpectedly created an experiment'
print(f'Pi {pi_version} / pi-autoresearch {extension_version}: extension and three skills registered')
PY
