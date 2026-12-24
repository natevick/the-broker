#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
work=$(mktemp -d "${TMPDIR:-/tmp}/cases-table.XXXXXX")
trap 'rm -rf "$work"' EXIT
go test -list . ./internal/... > "$work/go-tests"
for os in linux darwin; do
  grep -rhoE '^func Test[A-Za-z0-9_]+' --include="*_${os}_test.go" internal | sed 's/^func //' > "$work/$os-tests" || true
done
python3 -I - "$work" <<'PY'
import glob, os, re, sys

work = sys.argv[1]
packages, pending, problems, checked = {}, [], [], 0
for line in open(f"{work}/go-tests"):
    line = line.strip()
    if line.startswith("ok"):
        packages[line.split()[1].removeprefix("broker/")] = set(pending)
        pending = []
    elif re.match(r"(Test|Example|Fuzz|Benchmark)", line):
        pending.append(line)
other_os = set(open(f"{work}/linux-tests").read().split()) | set(open(f"{work}/darwin-tests").read().split())

tables = sorted(glob.glob("docs/migration/cases/*.tsv"))
for path in tables:
    name = os.path.basename(path)[:-4]
    rows = [line.split("\t") for line in open(path, encoding="utf-8").read().splitlines()]
    if any(len(row) != 3 for row in rows):
        problems.append(f"{name}: a line without three columns")
        continue
    if [row[0] for row in rows] != [str(i + 1) for i in range(len(rows))]:
        problems.append(f"{name}: numbers are not 1..{len(rows)}")
    for number, _, proof in rows:
        for item in proof.split(" "):
            kind, _, rest = item.partition(":")
            package, _, test = rest.rpartition(":")
            if kind != "go" or (test not in packages.get(package, ()) and test not in other_os):
                problems.append(f"{name} {number}: no Go test {item}")
    checked += len(rows)

for problem in problems:
    print("FAIL ", problem)
print(f"{checked} cases in {len(tables)} tables, {len(problems)} problems")
sys.exit(1 if problems or not checked else 0)
PY
