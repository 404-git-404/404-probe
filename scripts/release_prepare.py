"""Apply the release preparation changes to a disposable candidate clone."""
import json
import re


VERSION = r"v(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)"


def version_key(version):
    if not re.fullmatch(VERSION, version):
        raise ValueError(f"Expected a stable version, got {version!r}")
    parts = tuple(map(int, version[1:].split(".")))
    if max(parts) >= 2**64:
        raise ValueError(f"Version integer overflow: {version}")
    return parts


def prepare(root, target, start, notes, *, upgrade_floor=None):
    files = {}

    def read(name):
        if name not in files:
            files[name] = (root / name).read_bytes().decode("utf-8")
            if "\r" in files[name]:
                raise ValueError(f"{name}: expected LF")
        return files[name]

    def edit(name, pattern, replacement, count=1):
        files[name], found = re.subn(pattern, replacement, read(name), flags=re.MULTILINE)
        if found != count:
            raise ValueError(f"{name}: expected {count} matches, found {found} for {pattern}")

    installer = "install.sh"
    storage = "internal/storage/storage.go"
    previous = re.search(r'^readonly DEFAULT_VERSION="(' + VERSION + r')"$', read(installer), re.M)[1]
    if start != previous or version_key(target) <= version_key(start):
        raise ValueError(f"Expected {previous} as the start and a newer target")
    floor = upgrade_floor or start
    if version_key(floor) > version_key(start):
        raise ValueError("The upgrade floor exceeds the previous release")
    versions = json.loads(read("scripts/r31-versions.json"))["versions"]
    floor_schema = versions[floor]["schema"]
    first, last = version_key(floor), version_key(start)
    origins = sorted((version for version in versions if first <= version_key(version) <= last),
                     key=version_key, reverse=True)
    origins_zh = " 或 ".join(origins)
    target_schema = int(re.search(r"^const currentSchemaVersion = (\d+)$", read(storage), re.M)[1])
    if not 1 <= floor_schema <= target_schema:
        raise ValueError("The registered source schema exceeds the candidate schema")
    floor_version = re.search(r'compare_versions "\$1" (' + VERSION + r')\)', read(installer))[1]

    edit(installer, r'^readonly DEFAULT_VERSION="' + re.escape(previous) + '"$',
         f'readonly DEFAULT_VERSION="{target}"')
    edit(installer, r'(compare_versions "\$1" )' + re.escape(floor_version) + r"(?=\))",
         lambda match: match[1] + floor)
    guidance = (r"from release " + VERSION + r" \(PROBE_404_VERSION=" + VERSION + r"\)"
                r"(?: or " + VERSION + r" \(PROBE_404_VERSION=" + VERSION + r"\))?")
    edit(installer, guidance, f"from release {floor} (PROBE_404_VERSION={floor})", 4)
    edit(storage, r"^const minimumUpgradeSchemaVersion = \d+$",
         f"const minimumUpgradeSchemaVersion = {floor_schema}")
    edit(storage, guidance, f"from release {floor} (PROBE_404_VERSION={floor})")

    edit("cmd/server/installer_contract_test.go", f'DEFAULT_VERSION="{re.escape(previous)}"',
         f'DEFAULT_VERSION="{target}"')
    metadata_test = "cmd/release-metadata/main_test.go"
    edit(metadata_test, r'(\{"' + re.escape(previous) + r'", 2\})(?=\})',
         lambda match: match[1] + f', {{"{target}", 2}}')
    for name, count in (("scripts/build-release-assets.sh", 1),
                        ("scripts/test-install-banner.sh", 1),
                        ("scripts/test-release-build-gates.sh", 7)):
        edit(name, re.escape(previous) + r"(?![0-9])", target, count)

    digits = "cmd/server/installer_version_digits_test.go"
    upgrades = ", ".join(f'{{"{origin}", "{target}", true, true}}' for origin in origins)
    edit(digits, r'\}\{(?:\{"' + VERSION + r'", "' + VERSION + r'", true, true\}, )+\{"' + VERSION +
         r'", "' + VERSION + r'", false, false\}, \{"' + VERSION + r'", "' + VERSION +
         r'", true, false\}\} \{',
         f'}}{{{upgrades}, {{"{target}", "{start}", false, false}}, '
         f'{{"{target}", "{target}", true, false}}}} {{')
    if 'if [[ "$CURRENT" == v' in read(digits):
        edit(digits, r'(\$CURRENT" == )' + VERSION, lambda match: match[1] + start)
        edit(digits, r'("version":")' + VERSION, lambda match: match[1] + target)
        edit(digits, r'(\$PROBE_404_VERSION" == )' + VERSION, lambda match: match[1] + start)
        edit(digits, r'(row.to == ")' + VERSION, lambda match: match[1] + start)

    floor_test = "internal/storage/upgrade_floor_test.go"
    edit(floor_test, r'\[\]string\{"' + VERSION + r'"(?:, "' + VERSION + r'")*\}',
         f'[]string{{"{floor}"}}')
    shell_test = "scripts/test-upgrade-floor.sh"
    old_rejection_loop = r"^for identity in (v1\.0\.8 .+) unknown; do$"
    old_rejections = re.search(old_rejection_loop, read(shell_test), re.M)[1].split()
    rejected = sorted({version for version in (*old_rejections, "v1.3.0", floor_version)
                       if version_key(version) < first}, key=version_key)
    edit(shell_test, old_rejection_loop, f"for identity in {' '.join(rejected)} unknown; do")
    edit(shell_test, r"^for identity in " + VERSION + r" " + VERSION + r"; do$",
         f"for identity in {floor} {target}; do")
    edit(shell_test, r'(\$\{identity\}" == )' + VERSION + r"( ]]; then sed -i 's/)" +
         VERSION + "/" + VERSION + "/'",
         lambda match: f"{match[1]}{floor}{match[2]}{floor}/{target}/'")
    edit(shell_test, r'(" == )' + VERSION + r"(?= \]\]$)", lambda match: match[1] + target)
    edit(shell_test, r'("version":")' + VERSION + r'(?=","dirty":true)', lambda match: match[1] + floor)
    edit(shell_test, r"(grep -Fq 'PROBE_404_VERSION=)" + VERSION, lambda match: match[1] + floor)

    description = (f"数据库 schema 保持 {target_schema}。" if floor_schema == target_schema
                   else f"安装器会将数据库 schema 从 {floor_schema} 迁移到 {target_schema}。")

    notes_name = f"RELEASE_NOTES_{target}.md"
    notes_path = root / notes_name
    header = (f"# 404-probe {target}\n\n## 升级前必读\n\n支持从 {origins_zh} 升级。\n\n"
              f"{description}请保留受保护的升级备份。版本窗口只由安装器保证，手动替换二进制不保证。\n")
    supplied = notes or (read(notes_name) if notes_path.is_file() else None)
    if supplied is not None:
        if "\r" in supplied or not supplied.startswith(f"# 404-probe {target}\n"):
            raise ValueError("Release notes must start with the release heading and use LF")
        if f"支持从 {origins_zh} 升级" not in supplied or "手动替换二进制不保证" not in supplied:
            raise ValueError("Release notes must describe the selected upgrade window")
    files[notes_name] = supplied if supplied is not None else header

    for name, content in files.items():
        path = root / name
        encoded = content.encode("utf-8")
        if not path.exists() or path.read_bytes() != encoded:
            path.write_bytes(encoded)

    # The root keeps the notes of this release and the previous one. Older ones
    # stay in their tags and GitHub releases.
    for path in root.glob("RELEASE_NOTES_*.md"):
        # Releases before 1.0 were numbered in two parts, such as v0.6.
        found = re.fullmatch(r"RELEASE_NOTES_v([0-9]+(?:\.[0-9]+){1,2})\.md", path.name)
        if found and tuple(map(int, found[1].split("."))) < version_key(start):
            path.unlink()
