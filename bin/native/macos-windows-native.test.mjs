import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import {
  chmodSync,
  copyFileSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

const repoRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
const shScript = path.join(repoRoot, 'bin/native/cpampctl.sh');
const ps1Script = path.join(repoRoot, 'bin/native/cpampctl.ps1');

test('bin/native/cpampctl.sh passes bash -n syntax check', () => {
  const res = spawnSync('bash', ['-n', shScript], { encoding: 'utf8' });
  assert.equal(res.status, 0, res.stderr || res.stdout);
});

test('bin/native/cpampctl.ps1 contains v2 mode, DataDir initialization, strong PID checks, and migrate-from-v1 safety contract', () => {
  const content = readFileSync(ps1Script, 'utf8');
  assert.match(content, /function Test-V2Mode/);
  assert.match(content, /cpamp-launcher\.exe/);
  assert.match(content, /--mode=native/);
  assert.match(content, /launcher\.stop/);
  assert.match(content, /launcher\.ready/);
  assert.match(content, /\$DataDir\s*=/);
  assert.match(content, /Ensure-PrivateDirectory -Path \$DataDir/);
  assert.match(content, /function Test-PathsOverlap/);
  assert.match(content, /function Test-ProcessBelongsToDir/);
  assert.match(content, /function Invoke-MigrateFromV1/);
  assert.match(content, /'migrate-from-v1'/);
  assert.match(content, /'--confirm'/);
  assert.match(content, /--from-cpa-dir is not supported/);
  assert.match(content, /--external-cpa-url is not supported/);
  assert.match(content, /migrate-from-v1-state\.json/);
  assert.match(content, /'upgrade',\s*'preflight'/);
  assert.match(content, /'upgrade',\s*'verify'/);
});

test('macOS cpampctl.sh resolves bin/cpamp-launcher, starts/stops non-root, and generates valid LaunchAgent plist', { skip: process.platform !== 'darwin' }, () => {
  const tmpDir = mkdtempSync(path.join(os.tmpdir(), 'cpamp-darwin-native-'));
  try {
    const homeDir = path.join(tmpDir, 'home');
    const binDir = path.join(homeDir, 'bin');
    const plistDir = path.join(tmpDir, 'LaunchAgents');
    mkdirSync(binDir, { recursive: true });
    mkdirSync(plistDir, { recursive: true });

    const ctlPath = path.join(homeDir, 'cpampctl');
    copyFileSync(shScript, ctlPath);
    chmodSync(ctlPath, 0o755);

    const argsFile = path.join(tmpDir, 'launcher-args.txt');
    const fakeLauncher = path.join(binDir, 'cpamp-launcher');
    writeFileSync(
      fakeLauncher,
      [
        '#!/usr/bin/env bash',
        'set -euo pipefail',
        `printf "%s\\n" "$@" >"${argsFile}"`,
        'mkdir -p "${CPAMP_RUN_DIR}"',
        'for comp_spec in "runtime-supervisor:cpamp-runtime-supervisor" "manager:cpamp" "ingress:cpamp-ingress"; do',
        '  comp="${comp_spec%%:*}"; bin_name="${comp_spec#*:}"',
        `  "${binDir}/\${bin_name}" >/dev/null 2>&1 </dev/null &`,
        '  child_pid=$!',
        '  sleep 0.1',
        '  printf "pid=%s\\nstart=%s\\ncommand=%s\\n" "${child_pid}" "$(ps -o lstart= -p "${child_pid}" | awk \'{$1=$1;print}\')" "$(ps -o args= -p "${child_pid}" | awk \'{$1=$1;print}\')" >"${CPAMP_RUN_DIR}/${comp}.pid"',
        'done',
        'touch "${CPAMP_RUN_DIR}/launcher.ready"',
        "trap 'kill -9 $(jobs -p) 2>/dev/null || true; exit 0' TERM INT",
        'while true; do sleep 0.2; done',
        '',
      ].join('\n'),
    );
    chmodSync(fakeLauncher, 0o755);

    // Create stub v2 binaries so is_v2_mode auto-detects v2
    for (const name of ['cpamp', 'cpamp-ingress', 'cpamp-runtime-supervisor']) {
      const p = path.join(binDir, name);
      writeFileSync(p, '#!/usr/bin/env bash\ntrap "exit 0" TERM INT\nwhile true; do sleep 0.2; done\n');
      chmodSync(p, 0o755);
    }

    // 1. Test install --no-launchctl generating valid LaunchAgent plist XML
    const installOut = execFileSync(
      'bash',
      [ctlPath, 'install', '--home', homeDir, '--plist-dir', plistDir, '--no-launchctl'],
      { encoding: 'utf8' },
    );
    assert.match(installOut, /Installed macOS LaunchAgent:/);

    const plistPath = path.join(plistDir, 'io.cpamp.native.plist');
    assert.equal(existsSync(plistPath), true);
    const plistXml = readFileSync(plistPath, 'utf8');
    assert.match(plistXml, /<key>Label<\/key>\s*<string>io\.cpamp\.native<\/string>/);
    assert.match(plistXml, /<string>--mode=native<\/string>/);
    assert.match(plistXml, /cpamp-launcher<\/string>/);

    const plutilRes = spawnSync('plutil', ['-lint', plistPath], { encoding: 'utf8' });
    assert.equal(plutilRes.status, 0, plutilRes.stderr || plutilRes.stdout);

    // 2. Test non-root v2 start / status / stop using bin/cpamp-launcher
    const env = { ...process.env, CPAMP_HOME: homeDir, CPAMP_STARTUP_TIMEOUT_SEC: '10' };
    try {
      const startOut = execFileSync('bash', [ctlPath, 'start'], { env, encoding: 'utf8' });
      assert.match(startOut, /started with PID/);
      const recordedArgs = readFileSync(argsFile, 'utf8');
      assert.match(recordedArgs, /--mode=native/);
      assert.match(recordedArgs, /--home=/);

      const statusOut = execFileSync('bash', [ctlPath, 'status'], { env, encoding: 'utf8' });
      assert.match(statusOut, /is running with PID/);

      // Removing a child PID file must report degraded (exit 1) even if launcher.ready exists
      rmSync(path.join(homeDir, 'run', 'ingress.pid'), { force: true });
      const degradedRes = spawnSync('bash', [ctlPath, 'status'], { env, encoding: 'utf8' });
      assert.equal(degradedRes.status, 1, degradedRes.stdout + degradedRes.stderr);

      const stopOut = execFileSync('bash', [ctlPath, 'stop'], { env, encoding: 'utf8' });
      assert.match(stopOut, /stopped/);
    } finally {
      spawnSync('bash', [ctlPath, 'stop'], { env, encoding: 'utf8' });
    }
  } finally {
    rmSync(tmpDir, { force: true, recursive: true });
  }
});

test('macOS cpampctl.sh migrate-from-v1 invokes upgrade preflight/run/reconcile/verify without systemctl', { skip: process.platform !== 'darwin' }, () => {
  const tmpDir = mkdtempSync(path.join(os.tmpdir(), 'cpamp-darwin-migrate-'));
  try {
    const fromDir = path.join(tmpDir, 'v1');
    const homeDir = path.join(tmpDir, 'v2');
    const binDir = path.join(homeDir, 'bin');
    mkdirSync(fromDir, { recursive: true });
    mkdirSync(binDir, { recursive: true });

    const ctlPath = path.join(homeDir, 'cpampctl');
    copyFileSync(shScript, ctlPath);
    chmodSync(ctlPath, 0o755);

    const logFile = path.join(tmpDir, 'upgrade-calls.log');
    const fakeManager = path.join(binDir, 'cpamp');
    writeFileSync(
      fakeManager,
      [
        '#!/usr/bin/env bash',
        'set -euo pipefail',
        `printf "%s\\n" "$*" >>"${logFile}"`,
        '',
      ].join('\n'),
    );
    chmodSync(fakeManager, 0o755);

    // 1. Refuses non-dry-run without --confirm
    const noConfirmRes = spawnSync(
      'bash',
      [ctlPath, 'migrate-from-v1', '--from-dir', fromDir, '--home', homeDir],
      { encoding: 'utf8' },
    );
    assert.notEqual(noConfirmRes.status, 0);
    assert.match(noConfirmRes.stderr, /requires --confirm/);

    // 2. Refuses unsupported --from-cpa-dir and --external-cpa-url fail-closed
    const cpaDirRes = spawnSync(
      'bash',
      [ctlPath, 'migrate-from-v1', '--from-dir', fromDir, '--home', homeDir, '--from-cpa-dir', path.join(tmpDir, 'cpa'), '--confirm'],
      { encoding: 'utf8' },
    );
    assert.notEqual(cpaDirRes.status, 0);
    assert.match(cpaDirRes.stderr, /--from-cpa-dir is not supported/);

    const extUrlRes = spawnSync(
      'bash',
      [ctlPath, 'migrate-from-v1', '--from-dir', fromDir, '--home', homeDir, '--external-cpa-url', 'http://127.0.0.1:8317', '--confirm'],
      { encoding: 'utf8' },
    );
    assert.notEqual(extUrlRes.status, 0);
    assert.match(extUrlRes.stderr, /--external-cpa-url is not supported/);

    // 3. Refuses overlapping source and target paths
    const overlapRes = spawnSync(
      'bash',
      [ctlPath, 'migrate-from-v1', '--from-dir', homeDir, '--home', homeDir, '--confirm'],
      { encoding: 'utf8' },
    );
    assert.notEqual(overlapRes.status, 0);
    assert.match(overlapRes.stderr, /Refusing overlapping/);

    // 4. --dry-run runs preflight only and does not stop running 1.x PID
    const runDir = path.join(fromDir, 'run');
    mkdirSync(runDir, { recursive: true });
    const pidFile = path.join(runDir, 'cpamp.pid');
    writeFileSync(pidFile, `${process.pid}\n`);
    const dryRunRes = spawnSync(
      'bash',
      [ctlPath, 'migrate-from-v1', '--from-dir', fromDir, '--home', homeDir, '--dry-run'],
      { encoding: 'utf8' },
    );
    assert.equal(dryRunRes.status, 0, dryRunRes.stderr || dryRunRes.stdout);
    assert.match(dryRunRes.stdout, /Dry-run preflight completed/);

    // 5. --confirm with unverified running PID fails closed without killing
    const conflictRes = spawnSync(
      'bash',
      [ctlPath, 'migrate-from-v1', '--from-dir', fromDir, '--home', homeDir, '--confirm'],
      { encoding: 'utf8' },
    );
    assert.notEqual(conflictRes.status, 0);
    assert.match(conflictRes.stderr, /could not be strongly verified/);

    // 6. Clean --confirm migration succeeds and writes evidence under upgrade-bundle
    rmSync(pidFile, { force: true });
    writeFileSync(logFile, '');
    const out = execFileSync(
      'bash',
      [ctlPath, 'migrate-from-v1', '--from-dir', fromDir, '--home', homeDir, '--confirm'],
      { encoding: 'utf8' },
    );
    assert.match(out, /Migration from 1\.x to v2 completed and verified/);

    const calls = readFileSync(logFile, 'utf8').trim().split('\n');
    assert.equal(calls.length, 4);
    assert.match(calls[0], /^upgrade preflight --legacy .* --target-dir .* --bundle /);
    assert.match(calls[1], /^upgrade run --legacy .* --target .* --bundle /);
    assert.match(calls[2], /^upgrade reconcile --legacy .* --target .* --bundle .* --json$/);
    assert.match(calls[3], /^upgrade verify --legacy .* --target .* --bundle /);

    const stateFile = path.join(homeDir, 'upgrade-bundle', 'migrate-from-v1-state.json');
    assert.equal(existsSync(stateFile), true);
    const state = JSON.parse(readFileSync(stateFile, 'utf8'));
    assert.equal(state.status, 'completed');
  } finally {
    rmSync(tmpDir, { force: true, recursive: true });
  }
});

test('macOS cpampctl.sh escapes XML special characters (&) in LaunchAgent plist and passes plutil -lint', { skip: process.platform !== 'darwin' }, () => {
  const tmpDir = mkdtempSync(path.join(os.tmpdir(), 'cpamp-darwin-xml-'));
  try {
    const homeDir = path.join(tmpDir, 'A&B <Home>');
    const binDir = path.join(homeDir, 'bin');
    const plistDir = path.join(tmpDir, 'LaunchAgents');
    mkdirSync(binDir, { recursive: true });
    mkdirSync(plistDir, { recursive: true });

    const ctlPath = path.join(homeDir, 'cpampctl');
    copyFileSync(shScript, ctlPath);
    chmodSync(ctlPath, 0o755);

    const fakeLauncher = path.join(binDir, 'cpamp-launcher');
    writeFileSync(fakeLauncher, '#!/usr/bin/env bash\nexit 0\n');
    chmodSync(fakeLauncher, 0o755);

    execFileSync(
      'bash',
      [ctlPath, 'install', '--home', homeDir, '--plist-dir', plistDir, '--label', 'io.cpamp.a&b', '--no-launchctl'],
      { encoding: 'utf8' },
    );

    const plistPath = path.join(plistDir, 'io.cpamp.a&b.plist');
    assert.equal(existsSync(plistPath), true);
    const plistXml = readFileSync(plistPath, 'utf8');
    assert.match(plistXml, /io\.cpamp\.a&amp;b/);
    assert.match(plistXml, /A&amp;B &lt;Home&gt;/);

    const plutilRes = spawnSync('plutil', ['-lint', plistPath], { encoding: 'utf8' });
    assert.equal(plutilRes.status, 0, plutilRes.stderr || plutilRes.stdout);
  } finally {
    rmSync(tmpDir, { force: true, recursive: true });
  }
});
