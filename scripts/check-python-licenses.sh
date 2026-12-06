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


# Only the GNU family uses the "vN" shorthand in real metadata ("GPLv2",
# "LGPLv2+", "AGPLv3"); every other token must end at a word boundary, so
# "mitv2", "apachev2" and "mplv2" do not match. The GNU tail is a complete
# version grammar: version digits, an optional dotted part, then "+",
# "-or-later" or "-only" (each needing its own end boundary), so
# "LGPLv2.1foo", "LGPLv2+foo" and "LGPL-3.0foo" do not match.
GNU_FAMILY_TOKENS = {'gpl', 'agpl', 'lgpl'}
GNU_VERSION_TOKENS = {'lgpl-2.1', 'lgpl-3.0', 'agpl-3.0'}
GNU_VERSION_TAIL = (
    r'(?=$|[^a-z0-9.+-]'
    r'|\.(?![a-z0-9])|\+(?![a-z0-9])|-(?![a-z0-9])'
    r'|(?:v[0-9]+(?:\.[0-9]+)*|-[0-9]+(?:\.[0-9]+)*)'
    r'(?:\+(?=$|[^a-z0-9])'
    r'|-(?:or-later|only)(?=$|[^a-z0-9])'
    r'|(?=$|[^a-z0-9.+-]|\.(?![a-z0-9])))'
    r')')
VERSION_SUFFIX_TOKENS = GNU_FAMILY_TOKENS | GNU_VERSION_TOKENS


def token_tail(token):
    if token in GNU_FAMILY_TOKENS:
        return GNU_VERSION_TAIL
    if token in GNU_VERSION_TOKENS:
        # Same no-fallback rule as the family tail: "LGPL-2.1+" stays valid
        # at the end, but "LGPL-2.1+foo" and "AGPL-3.0-or-laterfoo" do not.
        return (r'(?=$|[^a-z0-9.+-]|\.(?![a-z0-9])'
                r'|\+(?=$|[^a-z0-9])'
                r'|-(?:or-later|only)(?=$|[^a-z0-9]))')
    return r'(?=$|[^a-z0-9])'


def token_matches(token, lowered):
    # Match whole tokens only: "permit" must not satisfy MIT, and
    # "mitochondria"/"mitfoo" must not either.
    pattern = r'(?<![a-z0-9])' + re.escape(token) + token_tail(token)
    return re.search(pattern, lowered) is not None


def token_opens_value(token, lowered):
    pattern = '^' + re.escape(token) + token_tail(token)
    return re.match(pattern, lowered) is not None


def is_non_lgpl_copyleft(lowered):
    return any(token_matches(token, lowered) for token in (
        'agpl', 'gpl', 'gnu affero general public license',
        'gnu general public license'))


SPDX_BRANCH_PATTERN = re.compile(r'[a-z0-9][a-z0-9.+-]*$')


def evaluate_license_expression(lowered, exception_tokens):
    """Evaluate short SPDX-style OR/AND expressions.

    Returns True/False when the value parses as an expression, None when it
    is ordinary text. AND requires every branch to be allowed; OR requires
    one allowed branch (the same policy as the npm collector, and the reason
    tld@0.13.1 "MPL-1.1 OR GPL-2.0-only OR LGPL-2.1-or-later" is allowed).
    """
    def branch_allowed(branch):
        branch = branch.strip()
        if not SPDX_BRANCH_PATTERN.fullmatch(branch):
            return None
        return any(token_matches(token, branch)
                   for token in allowed + exception_tokens)

    or_parts = re.split(r'\s+or\s+', lowered)
    if len(or_parts) > 1:
        results = []
        for part in or_parts:
            branches = [branch_allowed(branch)
                        for branch in re.split(r'\s+and\s+', part)]
            if any(result is None for result in branches):
                return None
            results.append(all(branches))
        return any(results)
    and_parts = re.split(r'\s+and\s+', lowered)
    if len(and_parts) > 1:
        branches = [branch_allowed(branch) for branch in and_parts]
        if any(result is None for result in branches):
            return None
        return all(branches)
    return None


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
# note can precede the real GPL title) and fail closed. A long MPL body
# quotes all three GNU titles in section 1.12 and therefore also fails
# closed; a real MPL dependency that only ships its license as a long body
# needs a package-scoped exception.
COPYLEFT_TITLE_PATTERNS = {
    'agpl': r'gnu affero general public license',
    'lgpl': r'gnu lesser general public license',
    'gpl': r'gnu general public license',
}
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
# A package-scoped exception may only rescue a long license body when the
# canonical title opens the body; a title embedded in unrelated prose must
# not inherit the exception.
ANCHOR_WINDOW = 120
# License-File bodies are read whole so a copyleft title near the end is not
# hidden by truncation; anything larger than this cannot be classified
# safely and fails closed.
MAX_LICENSE_FILE_BYTES = 65536


def classify_license_text(text):
    """Reduce a license value to (canonical text, anchored).

    anchored is True for short identifiers and whenever the copyleft title
    that determined the classification opens the body.
    """
    if not text:
        return '', True
    collapsed = ' '.join(text.split())
    if len(collapsed) <= MAX_IDENTIFIER_LENGTH:
        return collapsed, True
    lowered = collapsed.lower()
    families = {
        family for family, pattern in COPYLEFT_TITLE_PATTERNS.items()
        if re.search(pattern, lowered)
    }
    # Short SPDX identifiers ("GPL-3.0-only", "AGPLv3", "LGPL-2.1-or-later")
    # in the body count as their family even when the long title never
    # appears; otherwise a permissive head would hide them.
    has_agpl = 'agpl' in families or token_matches('agpl', lowered)
    has_lgpl = 'lgpl' in families or token_matches('lgpl', lowered)
    has_gpl = 'gpl' in families or token_matches('gpl', lowered)
    # An MPL title opening a body that also carries GNU family text (the
    # real MPL-2.0 body does this in section 1.12, and so can a forged one)
    # is ambiguous without a verifiable structure; fail closed for all three
    # families rather than fall through to the LGPL family.
    if ((has_agpl or has_gpl or has_lgpl)
            and re.search(r'\bmozilla public license', lowered[:ANCHOR_WINDOW])):
        return '', True
    if has_agpl:
        family = 'agpl'
    elif has_gpl and has_lgpl:
        return '', True
    elif has_gpl:
        return 'GNU General Public License', False
    elif has_lgpl:
        return 'GNU Lesser General Public License', False
    else:
        head = lowered[:400]
        for pattern, label in PERMISSIVE_TITLE_PATTERNS:
            if re.search(pattern, head):
                return label, True
        return '', True
    anchored = token_matches(
        COPYLEFT_TITLE_PATTERNS[family], lowered[:ANCHOR_WINDOW])
    return COPYLEFT_TITLE_LABELS[family], anchored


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
                    raw = dist.locate_file(str(member)).read_bytes()
                except OSError:
                    continue
                # The cap is on the file's bytes, before decoding.
                if len(raw) > MAX_LICENSE_FILE_BYTES:
                    # Too large to classify as a license body; fail closed
                    # rather than trusting a truncated prefix.
                    return ''
                text = raw.decode('utf-8', errors='replace')
                if text.strip():
                    return text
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
    raw_text = ' '.join(license_text.split())
    is_long = len(raw_text) > MAX_IDENTIFIER_LENGTH
    # SPDX operators are uppercase by convention ("MIT OR GPL-3.0-only").
    # Lowercase "or later" appears in ordinary license prose ("... v2 or
    # later (LGPLv2+)") and stays on the prose path.
    has_expression_operators = re.search(
        r'\b(?:OR|AND|WITH)\b', raw_text) is not None
    license_text, anchored = classify_license_text(license_text)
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
    if is_long:
        # The canonical title must open the body for the exception to apply;
        # the classified label itself always starts with the token.
        exception_matches = anchored and any(
            token_matches(token, lowered) for token in exception_tokens)
    else:
        # A short value must open with the exception token, at a real token
        # boundary ("GNU Affero General Public LicenseFoo" does not qualify).
        exception_matches = any(
            token_opens_value(token, lowered) for token in exception_tokens)
    if not is_long and has_expression_operators:
        verdict = evaluate_license_expression(lowered, exception_tokens)
        if verdict is not None:
            if verdict:
                inventory.append(f'{name}@{version}\t{display_text}')
            else:
                failures.append(f'{name}@{version}: {display_text}')
            continue
        # Uppercase operators that do not parse as an expression are
        # malformed; they must not fall back to the loose prose matching. An
        # exception match is exempt.
        if not exception_matches:
            failures.append(f'{name}@{version}: {display_text}')
            continue
    if (not is_long and not has_expression_operators
            and not exception_matches
            and re.search(r'\s+(?:or|and|with)\s+', lowered)
            and not (re.search(r'\bv\d+(?:\.\d+)*\s+or\s+later\b', lowered)
                     and 'lesser general public license' in lowered)):
        # Only the known LGPL classifier prose ("GNU Lesser General Public
        # License v2 or later (LGPLv2+)") may keep a lowercase operator; any
        # other lowercase operator text must not ride the allowlist.
        failures.append(f'{name}@{version}: {display_text}')
        continue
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
