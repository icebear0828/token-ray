import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';

const SOURCE_SCRIPT = path.resolve('scripts/build_desktop.sh');

function writeExecutable(filePath, content) {
  fs.mkdirSync(path.dirname(filePath), { recursive: true });
  fs.writeFileSync(filePath, content, { mode: 0o755 });
}

function createSandbox({
  osName = 'Darwin',
  arch = 'arm64',
  gitTag = 'v1.14.2',
  includeWailsInGopathOnly = false,
  omitWails = false,
} = {}) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'build-desktop-test-'));
  const repoDir = path.join(root, 'repo');
  const binDir = path.join(root, 'bin');
  const gopathDir = path.join(root, 'gopath');
  const logFile = path.join(root, 'calls.jsonl');

  fs.mkdirSync(path.join(repoDir, 'scripts'), { recursive: true });
  fs.mkdirSync(path.join(repoDir, 'frontend'), { recursive: true });
  fs.mkdirSync(binDir, { recursive: true });
  fs.mkdirSync(path.join(gopathDir, 'bin'), { recursive: true });
  fs.copyFileSync(SOURCE_SCRIPT, path.join(repoDir, 'scripts', 'build_desktop.sh'));
  fs.chmodSync(path.join(repoDir, 'scripts', 'build_desktop.sh'), 0o755);

  // Copy essential system utilities into isolated binDir so we control PATH completely.
  for (const util of ['bash', 'dirname', 'basename', 'mkdir', 'rm', 'cp', 'mv', 'chmod', 'install', 'cat', 'tr', 'sed', 'grep']) {
    for (const candidate of [`/bin/${util}`, `/usr/bin/${util}`]) {
      if (fs.existsSync(candidate)) {
        fs.symlinkSync(candidate, path.join(binDir, util));
        break;
      }
    }
  }

  const loggerSnippet = `
record_call() {
  local tool="$1"
  shift
  node_bin="${process.execPath}"
  "$node_bin" -e '
    const fs = require("node:fs");
    const [logFile, tool, cwd, cgoLdflags, cgoEnabled, ...args] = process.argv.slice(1);
    fs.appendFileSync(logFile, JSON.stringify({ tool, cwd, cgoLdflags, cgoEnabled, args }) + "\\n");
  ' "${logFile}" "$tool" "$PWD" "\${CGO_LDFLAGS:-}" "\${CGO_ENABLED:-}" "$@"
}
`;

  writeExecutable(
    path.join(binDir, 'uname'),
    `#!/usr/bin/env bash
if [[ "\${1:-}" == "-m" ]]; then
  echo "${arch}"
else
  echo "${osName}"
fi
`,
  );

  writeExecutable(
    path.join(binDir, 'git'),
    `#!/usr/bin/env bash
${loggerSnippet}
record_call git "$@"
if [[ "${gitTag}" == "" ]]; then
  exit 128
fi
echo "${gitTag}"
`,
  );

  writeExecutable(
    path.join(binDir, 'npm'),
    `#!/usr/bin/env bash
${loggerSnippet}
record_call npm "$@"
`,
  );

  writeExecutable(
    path.join(binDir, 'go'),
    `#!/usr/bin/env bash
${loggerSnippet}
record_call go "$@"
if [[ "\${1:-}" == "env" && "\${2:-}" == "GOPATH" ]]; then
  echo "${gopathDir}"
  exit 0
fi
out=""
prev=""
for arg in "$@"; do
  if [[ "$prev" == "-o" ]]; then
    out="$arg"
    break
  fi
  prev="$arg"
done
if [[ -n "$out" ]]; then
  mkdir -p "$(dirname "$out")"
  printf "REAL_GO_BINARY" > "$out"
  chmod 0755 "$out"
fi
`,
  );

  if (!omitWails) {
    const wailsTargetDir = includeWailsInGopathOnly ? path.join(gopathDir, 'bin') : binDir;
    writeExecutable(
      path.join(wailsTargetDir, 'wails'),
      `#!/usr/bin/env bash
${loggerSnippet}
record_call wails "$@"
app_dir="build/bin/AI Flight Dashboard.app/Contents"
mkdir -p "$app_dir/MacOS" "$app_dir/Resources"
# Reproduce Wails root-dir dummy archive behavior: mode 0644 (non-executable)
printf "DUMMY_WAILS_ARCHIVE" > "$app_dir/MacOS/ai-flight-dashboard"
chmod 0644 "$app_dir/MacOS/ai-flight-dashboard"
cat > "$app_dir/Info.plist" <<'EOF'
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict></dict></plist>
EOF
`,
    );
  }

  writeExecutable(
    path.join(binDir, 'plutil'),
    `#!/usr/bin/env bash
${loggerSnippet}
record_call plutil "$@"
`,
  );

  writeExecutable(
    path.join(binDir, 'codesign'),
    `#!/usr/bin/env bash
${loggerSnippet}
record_call codesign "$@"
for last; do :; done
if [[ -d "$last" ]]; then
  bin_path="$last/Contents/MacOS/ai-flight-dashboard"
  if [[ ! -x "$bin_path" ]]; then
    echo "codesign check failed: $bin_path is not executable" >&2
    exit 1
  fi
fi
`,
  );

  return {
    root,
    repoDir,
    binDir,
    logFile,
    readCalls() {
      if (!fs.existsSync(logFile)) return [];
      return fs
        .readFileSync(logFile, 'utf8')
        .trim()
        .split('\n')
        .filter(Boolean)
        .map((line) => JSON.parse(line));
    },
    cleanup() {
      fs.rmSync(root, { recursive: true, force: true });
    },
  };
}

test('build_desktop.sh stamps git tag version, discovers GOPATH wails, fixes 0644 bundle binary, and updates Info.plist', (t) => {
  const sb = createSandbox({
    osName: 'Darwin',
    arch: 'arm64',
    gitTag: 'v1.14.2',
    includeWailsInGopathOnly: true,
  });
  t.after(() => sb.cleanup());

  execFileSync(path.join(sb.binDir, 'bash'), [path.join(sb.repoDir, 'scripts', 'build_desktop.sh')], {
    cwd: sb.root, // Run outside repoDir to verify working-directory independence
    env: { PATH: sb.binDir, HOME: sb.root },
    encoding: 'utf8',
  });

  const calls = sb.readCalls();
  const wailsCall = calls.find((c) => c.tool === 'wails');
  assert.ok(wailsCall, 'expected wails build to be invoked via GOPATH/bin');
  assert.ok(wailsCall.args.includes('-s'), 'expected wails build to pass -s so frontend is not rebuilt twice');
  assert.ok(wailsCall.args.includes('-skipbindings'), 'expected wails build to pass -skipbindings');
  assert.ok(
    wailsCall.args.includes('darwin/arm64'),
    `expected darwin/arm64 platform, got ${wailsCall.args.join(' ')}`,
  );

  const goBuildCall = calls.find((c) => c.tool === 'go' && c.args[0] === 'build');
  assert.ok(goBuildCall, 'expected go build call');
  assert.equal(goBuildCall.cgoEnabled, '1');
  assert.equal(goBuildCall.cgoLdflags, '-framework UniformTypeIdentifiers');
  assert.match(
    goBuildCall.args.join(' '),
    /-X ai-flight-dashboard\/internal\/updater\.CurrentVersion=v1\.14\.2/,
  );

  const appBinary = path.join(
    sb.repoDir,
    'build/bin/AI Flight Dashboard.app/Contents/MacOS/ai-flight-dashboard',
  );
  assert.equal(fs.readFileSync(appBinary, 'utf8'), 'REAL_GO_BINARY');
  const mode = fs.statSync(appBinary).mode & 0o777;
  assert.equal(mode & 0o111, 0o111, `expected executable permissions on .app binary, got 0${mode.toString(8)}`);

  const plutilCalls = calls.filter((c) => c.tool === 'plutil');
  assert.ok(
    plutilCalls.some((c) => c.args.includes('CFBundleVersion') && c.args.includes('1.14.2')),
    'expected CFBundleVersion=1.14.2',
  );
  assert.ok(
    plutilCalls.some((c) => c.args.includes('CFBundleShortVersionString') && c.args.includes('1.14.2')),
    'expected CFBundleShortVersionString=1.14.2',
  );

  const codesignVerify = calls.find((c) => c.tool === 'codesign' && c.args.includes('--verify'));
  assert.ok(codesignVerify, 'expected codesign --verify check');
});

test('build_desktop.sh falls back cleanly on untagged repo and detects x86_64 macOS', (t) => {
  const sb = createSandbox({
    osName: 'Darwin',
    arch: 'x86_64',
    gitTag: '',
  });
  t.after(() => sb.cleanup());

  execFileSync(path.join(sb.binDir, 'bash'), [path.join(sb.repoDir, 'scripts', 'build_desktop.sh')], {
    cwd: sb.repoDir,
    env: { PATH: sb.binDir, HOME: sb.root },
    encoding: 'utf8',
  });

  const calls = sb.readCalls();
  const wailsCall = calls.find((c) => c.tool === 'wails');
  assert.ok(wailsCall.args.includes('darwin/amd64'), 'expected darwin/amd64 on x86_64 mac');

  const goBuildCall = calls.find((c) => c.tool === 'go' && c.args[0] === 'build');
  assert.match(goBuildCall.args.join(' '), /-X ai-flight-dashboard\/internal\/updater\.CurrentVersion=dev/);

  const plutilCalls = calls.filter((c) => c.tool === 'plutil');
  assert.ok(
    plutilCalls.some((c) => c.args.includes('CFBundleShortVersionString') && c.args.includes('0.0.0')),
    'expected Info.plist version fallback 0.0.0 when untagged',
  );
});

test('build_desktop.sh normalizes APP_VERSION override without leading v', (t) => {
  const sb = createSandbox({ osName: 'Darwin', arch: 'arm64', gitTag: 'v1.0.0' });
  t.after(() => sb.cleanup());

  execFileSync(path.join(sb.binDir, 'bash'), [path.join(sb.repoDir, 'scripts', 'build_desktop.sh')], {
    cwd: sb.repoDir,
    env: { PATH: sb.binDir, HOME: sb.root, APP_VERSION: '1.15.0' },
    encoding: 'utf8',
  });

  const calls = sb.readCalls();
  const goBuildCall = calls.find((c) => c.tool === 'go' && c.args[0] === 'build');
  assert.match(
    goBuildCall.args.join(' '),
    /-X ai-flight-dashboard\/internal\/updater\.CurrentVersion=v1\.15\.0/,
  );

  const plutilCalls = calls.filter((c) => c.tool === 'plutil');
  assert.ok(
    plutilCalls.some((c) => c.args.includes('CFBundleShortVersionString') && c.args.includes('1.15.0')),
  );
});

test('build_desktop.sh fails fast with install hint when wails CLI is missing on macOS', (t) => {
  const sb = createSandbox({ osName: 'Darwin', arch: 'arm64', omitWails: true });
  t.after(() => sb.cleanup());

  assert.throws(
    () =>
      execFileSync(path.join(sb.binDir, 'bash'), [path.join(sb.repoDir, 'scripts', 'build_desktop.sh')], {
        cwd: sb.repoDir,
        env: { PATH: sb.binDir, HOME: sb.root },
        encoding: 'utf8',
      }),
    /wails/i,
  );
});
