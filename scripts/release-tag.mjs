#!/usr/bin/env node
/**
 * 打 tag 并发版，自动绕开 GitHub 的 [skip ci] 静默跳过陷阱。
 *
 * 背景：GitHub 规定 tag 指向的 commit 若含 [skip ci]/[no ci]/[skip actions]/
 * skip-checks:true，则该 tag 的 push 不会触发任何 workflow，且 run 列表里
 * 完全没有记录，看起来就像“打 tag 没反应”。CI 自动提交的 latest.json 以前
 * 就带 [skip ci]，用户 pull 后直接在 HEAD 上打 tag 就会踩坑。
 *
 * 本脚本：
 *   1. 从 HEAD 向上找一个「干净」的基点（message 不含 skip 标记）；
 *   2. 检查 tag 是否已存在（本地 + 远端）；
 *   3. 创建 annotated tag 并走代理 push；
 *   4. 用 gh 查询 GitHub，确认 CI 真的被这个 tag 触发了。
 *
 * 用法：
 *   node scripts/release-tag.mjs v0.6.28
 *   node scripts/release-tag.mjs v0.6.28 --dry-run          # 只看计划，不执行
 *   node scripts/release-tag.mjs v0.6.28 --no-proxy         # 直连推送
 *   node scripts/release-tag.mjs v0.6.28 --base=<sha>       # 指定基点，跳过自动查找
 *   node scripts/release-tag.mjs v0.6.28 --wait=15          # 等待 CI 触发的秒数
 *
 * 环境变量：
 *   RELEASE_PROXY   覆盖代理地址（默认 http://127.0.0.1:7897）
 */
import { execFileSync } from 'node:child_process';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const root = join(dirname(fileURLToPath(import.meta.url)), '..');
const PROXY = process.env.RELEASE_PROXY || 'http://127.0.0.1:7897';
const SKIP_RE = /\[(skip\s*ci|no\s*ci|skip\s*actions)\]|skip-checks\s*:\s*true/i;
const MAX_WALK = 30; // 最多向上回溯多少个 commit，防止误伤

// ---- 解析参数 ----
const args = process.argv.slice(2);
let dryRun = false;
let noProxy = false;
let waitSeconds = 8;
let explicitBase = null;
let version = null;

for (const a of args) {
  if (a === '--dry-run') dryRun = true;
  else if (a === '--no-proxy') noProxy = true;
  else if (a.startsWith('--wait=')) waitSeconds = Number(a.slice('--wait='.length)) || 8;
  else if (a.startsWith('--base=')) explicitBase = a.slice('--base='.length);
  else if (a.startsWith('--')) fail(`未知选项: ${a}`);
  else if (!version) version = a;
  else fail('参数过多，只能指定一个版本号');
}

if (!version) {
  fail('用法: node scripts/release-tag.mjs vX.Y.Z [--dry-run] [--no-proxy] [--base=<sha>] [--wait=8]');
}
version = version.trim();
if (!/^v\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?$/.test(version)) {
  fail(`版本号格式不合法: "${version}"，应形如 v1.2.3`);
}

// ---- git / gh 封装 ----
function git(args, { allowFail = false } = {}) {
  try {
    return execFileSync('git', args, {
      cwd: root,
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'pipe'],
    }).trim();
  } catch (e) {
    if (allowFail) return null;
    fail(`git ${args.join(' ')} 失败: ${(e.stderr || e.message).trim()}`);
  }
}

function gitNet(args) {
  const proxyArgs = noProxy ? [] : ['-c', `http.proxy=${PROXY}`];
  try {
    return execFileSync('git', [...proxyArgs, ...args], {
      cwd: root,
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'pipe'],
    }).trim();
  } catch (e) {
    fail(`git ${args.join(' ')} 失败: ${(e.stderr || e.message).trim()}` +
      (noProxy ? '' : `\n（当前走代理 ${PROXY}，可试 --no-proxy 或设置 RELEASE_PROXY）`));
  }
}

function ghApi(path, jq) {
  try {
    return execFileSync('gh', ['api', path, '--jq', jq], {
      cwd: root,
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'ignore'],
    }).trim();
  } catch {
    return null; // gh 不可用 / 未登录 / 网络问题，调用方按“无法确认”处理
  }
}

function fail(msg) {
  console.error(`[release-tag] 错误: ${msg}`);
  process.exit(1);
}

function sleepSync(ms) {
  Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, ms);
}

function subject(sha) {
  return git(['log', '-1', '--format=%s', sha]);
}

function hasSkipMarker(sha) {
  return SKIP_RE.test(git(['log', '-1', '--format=%B', sha]));
}

// ---- 1. 选基点 ----
let base = explicitBase || 'HEAD';
const skipped = [];
if (!explicitBase) {
  let walked = 0;
  while (hasSkipMarker(base)) {
    if (walked >= MAX_WALK) {
      fail(`向上回溯 ${MAX_WALK} 个 commit 仍全是 skip-ci 标记，请在 --base 中显式指定基点`);
    }
    const sha = git(['rev-parse', base]);
    skipped.push(`${sha.slice(0, 7)} ${subject(sha)}`);
    base = `${sha}^`;
    walked++;
  }
}
const baseSha = git(['rev-parse', base]);
const baseSubject = subject(baseSha);

console.log(`[release-tag] tag      : ${version}`);
console.log(`[release-tag] 基点     : ${baseSha.slice(0, 7)} ${baseSubject}`);
if (skipped.length) {
  console.log(`[release-tag] 跳过了 ${skipped.length} 个含 skip-ci 标记的 commit（通常为 CI 自动提交的 latest.json，仅元数据）:`);
  for (const s of skipped) console.log(`[release-tag]   - ${s}`);
}

// ---- 2. 检查状态 ----
const dirty = git(['status', '--porcelain']);
if (dirty) {
  console.log('[release-tag] 注意: 工作区有未提交改动，tag 只包含已提交内容:');
  for (const line of dirty.split('\n').slice(0, 10)) console.log(`[release-tag]   ${line}`);
}

if (git(['rev-parse', '-q', '--verify', `refs/tags/${version}`], { allowFail: true })) {
  fail(`本地已存在 tag ${version}。若要重打，请先 git tag -d ${version}`);
}
const remoteTag = gitNet(['ls-remote', '--tags', 'origin', `refs/tags/${version}`]);
if (remoteTag) {
  fail(`远端已存在 tag ${version}。若要重打，请先 git push origin :refs/tags/${version}`);
}

if (dryRun) {
  console.log('[release-tag] --dry-run：以上为计划，未做任何改动。');
  process.exit(0);
}

// ---- 3. 创建并推送 tag ----
git(['tag', '-a', version, '-m', version, baseSha]);
console.log(`[release-tag] 已创建 annotated tag ${version}`);
gitNet(['push', 'origin', `refs/tags/${version}`]);
console.log(`[release-tag] 已推送 tag ${version}${noProxy ? '（直连）' : `（经 ${PROXY}）`}`);

// ---- 4. 确认 CI 触发 ----
const remoteUrl = git(['config', '--get', 'remote.origin.url']);
const m = remoteUrl.match(/github\.com[/:]([^/]+)\/([^/.]+?)(?:\.git)?$/);
if (!m) {
  console.log('[release-tag] 无法从 remote URL 解析仓库名，跳过 CI 验证。');
  process.exit(0);
}
const slug = `${m[1]}/${m[2]}`;
const jq = `.workflow_runs[] | select(.head_branch=="${version}") | [.id, .status, .html_url] | @tsv`;

let runLine = null;
const tries = Math.max(1, Math.ceil(waitSeconds / 3));
for (let i = 0; i < tries; i++) {
  sleepSync(Math.ceil(waitSeconds / tries) * 1000);
  runLine = ghApi(`repos/${slug}/actions/runs?event=push&per_page=15`, jq);
  if (runLine) break;
}

if (runLine) {
  const [id, status, url] = runLine.split('\t');
  console.log(`[release-tag] CI 已触发: run #${id} (${status})`);
  console.log(`[release-tag] ${url}`);
} else {
  console.log('[release-tag] 警告: 未能确认 CI 已被触发。可能原因：');
  console.log('[release-tag]   - gh 未登录或网络问题（脚本无法查询 GitHub）；');
  console.log('[release-tag]   - tag 指向的 commit 仍含 skip 标记（检查 --base 指定的基点）；');
  console.log('[release-tag]   - GitHub 事件处理有延迟，稍后手动查看 Actions 页面。');
  console.log(`[release-tag] https://github.com/${slug}/actions`);
}
