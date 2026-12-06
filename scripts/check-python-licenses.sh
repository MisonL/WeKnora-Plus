#!/usr/bin/env bash
# Check the docreader Python dependency licenses against the allowlist.
#
# Requires uv (already used by the docreader image and CI). The inventory is
# printed and optionally written to licenses/python-inventory.txt.
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
allowlist="${repo_root}/licenses/python-allowlist.txt"
inventory="${repo_root}/licenses/python-inventory.txt"
tmp="$(mktemp -d)"
trap 'rm -rf "${tmp}"' EXIT

cd "${repo_root}/docreader"
uv sync --locked --no-dev
uv run --with pip-licenses==5.0.0 pip-licenses --format=json --with-license-file --no-license-path > "${tmp}/licenses.json"

# The checker resolves pip-licenses UNKNOWN entries through importlib.metadata,
# so it must run inside the project environment (uv run), not system python3.
uv run --with pip-licenses==5.0.0 python - "${tmp}/licenses.json" "${allowlist}" "${inventory}" <<'PY'
import json
import re
import sys
import importlib.metadata as importlib_metadata

licenses_path, allowlist_path, inventory_path = sys.argv[1:4]
# Allowlist entries are either generic license-family tokens or package-scoped
# copyleft exceptions written as "pkg:<package>=<license token>". A package
# may list several exception tokens; each only matches the named package, and
# the same license text on any other package still fails the copyleft guard.
allowed = []
package_exceptions = {}
for raw in open(allowlist_path, encoding='utf-8'):
    line = raw.strip()
    if not line or line.startswith('#'):
        continue
    if line.lower().startswith('pkg:'):
        package, _, token = line[4:].partition('=')
        if package.strip() and token.strip():
            package_exceptions.setdefault(
                package.strip().lower(), []).append(token.strip().lower())
        continue
    allowed.append(line.lower())


def token_matches(token, lowered):
    # Match at a word start only: "permit" must not satisfy the MIT token.
    return re.search(r'(?<![a-z0-9])' + re.escape(token), lowered) is not None


def is_non_lgpl_copyleft(lowered):
    return any(token_matches(token, lowered) for token in (
        'agpl', 'gpl', 'gnu affero general public license',
        'gnu general public license'))


# License prose (a License-File body or a legacy License field carrying the
# full text) must never be substring-matched: GPLv3 body text mentions "LGPL"
# and contains words like "permit" (which contains the MIT token), so prose
# would slip past the copyleft guard. Long values are therefore reduced to a
# canonical license title; unrecognized prose becomes an empty string and
# fails the gate (fail closed). The whole body is scanned for copyleft titles,
# not just the head: a permissive title up front must not hide GPL text later.
# A real AGPL body quotes "GNU General Public License" (section 13), so an
# AGPL title wins over GPL references; LGPL and GPL titles together in one
# body are ambiguous (LGPL texts quote the GPL, and a forged compatibility
# note can precede the real GPL title) and fail closed.
COPYLEFT_TITLE_PATTERNS = [
    ('agpl', r'gnu affero general public license'),
    ('lgpl', r'gnu lesser general public license'),
    ('gpl', r'gnu general public license'),
]
COPYLEFT_TITLE_LABELS = {
    'agpl': 'GNU Affero General Public License',
    'lgpl': 'GNU Lesser General Public License',
    'gpl': 'GNU General Public License',
}
PERMISSIVE_TITLE_PATTERNS = [
    (r'the mit license|\bmit license', 'MIT License'),
    (r'\bapache license', 'Apache License 2.0'),
    (r'\bmozilla public license', 'Mozilla Public License 2.0'),
    (r'\bisc license', 'ISC License'),
    (r'\bbsd[ -]', 'BSD License'),
]
MAX_IDENTIFIER_LENGTH = 200


def classify_license_text(text):
    if not text:
        return ''
    collapsed = ' '.join(text.split())
    if len(collapsed) <= MAX_IDENTIFIER_LENGTH:
        return collapsed
    lowered = collapsed.lower()
    families = {
        family for family, pattern in COPYLEFT_TITLE_PATTERNS
        if re.search(pattern, lowered)
    }
    if 'agpl' in families:
        return COPYLEFT_TITLE_LABELS['agpl']
    if 'lgpl' in families and 'gpl' in families:
        return ''
    if families:
        return COPYLEFT_TITLE_LABELS[sorted(families)[0]]
    head = lowered[:400]
    for pattern, label in PERMISSIVE_TITLE_PATTERNS:
        if re.search(pattern, head):
            return label
    return ''


def resolve_metadata_license(name):
    """Fallback when pip-licenses reports UNKNOWN: read the distribution
    metadata directly (PEP 639 License-Expression, legacy License field,
    then License classifiers)."""
    try:
        metadata = importlib_metadata.metadata(name)
    except importlib_metadata.PackageNotFoundError:
        return ''
    expression = (metadata.get('License-Expression') or '').strip()
    if expression and expression.upper() != 'UNKNOWN':
        return expression
    legacy = (metadata.get('License') or '').strip()
    if legacy and legacy.upper() != 'UNKNOWN':
        return legacy
    for classifier in metadata.get_all('Classifier') or []:
        if classifier.startswith('License ::'):
            return classifier.rsplit('::', 1)[-1].strip()
    # Some wheels (docx2txt 0.9) carry only License-File metadata. Read the
    # beginning of that file through the distribution reader; the result is
    # reduced to a bounded identifier by classify_license_text (prose never
    # reaches the matching logic); whatever text it
    # yields still faces the GPL guard and the allowlist below.
    try:
        dist = importlib_metadata.distribution(name)
        wanted = [
            entry.rsplit('/', 1)[-1]
            for entry in (metadata.get_all('License-File') or [])
        ]
        for member in dist.files or []:
            if wanted and member.name in wanted:
                try:
                    text = dist.locate_file(str(member)).read_text(
                        encoding='utf-8', errors='replace')
                except OSError:
                    continue
                if text.strip():
                    return text[:4096]
    except importlib_metadata.PackageNotFoundError:
        pass
    return ''


entries = json.load(open(licenses_path, encoding='utf-8'))
failures = []
inventory = []

for entry in entries:
    name = entry.get('Name', '?')
    version = entry.get('Version', '?')
    license_text = (entry.get('License') or '').strip()
    if not license_text or license_text.upper() == 'UNKNOWN':
        license_text = resolve_metadata_license(name)
    license_text = classify_license_text(license_text)
    lowered = license_text.lower()
    # Keep the evidence line readable: short identifiers and canonical titles
    # are shown as-is, trimmed only when unusually long.
    display_text = ' '.join(license_text.split())
    if len(display_text) > 80:
        display_text = display_text[:77] + '...'

    if not license_text:
        failures.append(f'{name}@{version}: missing license')
        continue
    exception_tokens = package_exceptions.get(name.strip().lower(), [])
    exception_matches = any(
        token_matches(token, lowered) for token in exception_tokens)
    if is_non_lgpl_copyleft(lowered) and not exception_matches:
        failures.append(f'{name}@{version}: {display_text}')
        continue
    if not exception_matches and not any(
            token_matches(token, lowered) for token in allowed):
        failures.append(f'{name}@{version}: {display_text}')
        continue

    inventory.append(f'{name}@{version}\t{display_text}')

with open(inventory_path, 'w', encoding='utf-8') as handle:
    handle.write('\n'.join(sorted(inventory)) + '\n')

print(f'checked {len(entries)} Python packages; {len(failures)} failure(s)')
print('\n'.join(sorted(inventory)))

if failures:
    print('\nDisallowed or unknown Python licenses:', file=sys.stderr)
    for failure in failures:
        print(f'  {failure}', file=sys.stderr)
    sys.exit(1)
PY
