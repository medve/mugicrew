import { verifyReceipt } from "./receipt.mjs";
import assert from "node:assert/strict";
import { execFileSync, spawn, spawnSync } from "node:child_process";
import { once } from "node:events";
import fs from "node:fs";
import net from "node:net";
import path from "node:path";
import { createInterface } from "node:readline/promises";
import { setTimeout as sleep } from "node:timers/promises";

const [prepared, volume] = process.argv.slice(2);
assert(
  prepared && /^[a-zA-Z0-9][a-zA-Z0-9_.-]+$/.test(volume),
  "supply prepared directory and native Claude login volume",
);
const tools = fs.realpathSync(prepared);
const root = fs.mkdtempSync(path.join(fs.realpathSync("/tmp"), "mugi-seq-"));
const repo = path.join(root, "repo");
const config = path.join(repo, ".git/mugicrew/config.toml");
const image = fs.readFileSync(path.join(tools, "image-id"), "utf8").trim();
assert.match(image, /^sha256:[0-9a-f]{64}$/);
const local = (name) => path.join(root, name);
for (const dir of ["repo", "db", "home", "tmp", "shims", "connection"])
  fs.mkdirSync(local(dir), { mode: 0o700 });
const which = (name) =>
  path.resolve(execFileSync("which", [name], { encoding: "utf8" }).trim());
const codex = which("codex"),
  docker = which("docker"),
  dolt = which("dolt"),
  bd = which("bd");
const socket = local("db.sock");
const env = {
  HOME: local("home"),
  TMPDIR: local("tmp"),
  SHELL: "/bin/sh",
  PATH: [local("shims"), path.join(tools, "bin"), "/usr/bin", "/bin"].join(":"),
  GIT_CONFIG_NOSYSTEM: "1",
  GIT_CONFIG_GLOBAL: "/dev/null",
  GIT_AUTHOR_NAME: "Fixture",
  GIT_AUTHOR_EMAIL: "fixture@localhost",
  GIT_COMMITTER_NAME: "Fixture",
  GIT_COMMITTER_EMAIL: "fixture@localhost",
  BEADS_DIR: path.join(repo, ".beads"),
  BEADS_ACTOR: "cutover@fixture",
  BD_DISABLE_METRICS: "1",
  BEADS_DOLT_SERVER_SOCKET: socket,
  CODEX_HOME: fs.realpathSync(
    process.env.CODEX_HOME || path.join(process.env.HOME, ".codex"),
  ),
  PARITY_ROOT: repo,
  PARITY_TEST_BINARY: path.join(tools, "bin/parity.test"),
  PARITY_OBSERVE_LAUNCH: "1",
  MUGICREW_POLL_INTERVAL: "2s",
};
function run(bin, args, environment = env) {
  return execFileSync(bin, args, {
    cwd: repo,
    env: environment,
    encoding: "utf8",
    timeout: 60000,
    stdio: ["ignore", "pipe", "pipe"],
  }).trim();
}
const git = (...args) => run("git", args),
  graph = (...args) => run(bd, args);
const mugi = (...args) => run("mugicrew", args);
const quote = (s) => "'" + s.replaceAll("'", "'\\''") + "'";
function shim(name, body) {
  fs.writeFileSync(
    local("shims/" + name),
    "#!/bin/sh\nset -eu\n" + body + "\n",
    { mode: 0o755 },
  );
}
fs.symlinkSync(bd, local("shims/bd"));
fs.symlinkSync(dolt, local("shims/dolt"));
shim(
  "codex",
  "export PARITY_NATIVE_CLI=codex PARITY_NATIVE_BINARY=" +
    quote(codex) +
    ' MUGICREW_PARITY_NATIVE_SHIM=1\nexec "$PARITY_TEST_BINARY" "$@"',
);
const docs = path.join(
  env.HOME,
  process.platform === "darwin" ? "Library/Caches" : ".cache",
  "mugicrew/crewdocs",
);
fs.mkdirSync(docs, { recursive: true });
fs.writeFileSync(local("gitconfig"), "[safe]\n directory = " + repo + "\n");
fs.writeFileSync(local("review-launches.jsonl"), "");
fs.chmodSync(local("review-launches.jsonl"), 0o666);
const container = [
  "run",
  "--rm",
  "--read-only",
  "--cap-drop",
  "ALL",
  "--security-opt",
  "no-new-privileges",
  "--tmpfs",
  "/tmp",
  "--mount",
  "type=volume,source=" + volume + ",target=/home/worker",
];
const bind = (source, target, ro = true) => [
  "--mount",
  "type=bind,source=" + source + ",target=" + target + (ro ? ",readonly" : ""),
];
const review = [
  ...container,
  ...bind(repo, repo),
  ...bind(docs, docs),
  ...bind(local("connection"), "/fixture-graph"),
  ...bind(local("gitconfig"), "/etc/gitconfig.fixture"),
  ...bind(
    local("review-launches.jsonl"),
    local("provider-launches.jsonl"),
    false,
  ),
  "-w",
  repo,
  image,
  "env",
  "-i",
  "HOME=/home/worker",
  "PATH=/usr/local/bin:/usr/bin:/bin",
  "SHELL=/bin/sh",
  "TMPDIR=/tmp",
  "GIT_CONFIG_NOSYSTEM=1",
  "GIT_CONFIG_GLOBAL=/etc/gitconfig.fixture",
  "BEADS_DIR=/fixture-graph",
  "BEADS_ACTOR=cutover@fixture",
  "BD_DISABLE_METRICS=1",
  "PARITY_ROOT=" + repo,
  "PARITY_NATIVE_BINARY=/usr/local/bin/claude",
  "PARITY_NATIVE_CLI=claude",
  "MUGICREW_PARITY_NATIVE_SHIM=1",
  "PARITY_OBSERVE_LAUNCH=1",
  "/usr/local/bin/parity-check",
];
shim(
  "claude",
  'test "$PWD" = ' +
    quote(repo) +
    "\nexec " +
    [docker, ...review].map(quote).join(" ") +
    ' "$@"',
);
const save = (file, obj) =>
  fs.writeFileSync(local(file), JSON.stringify(obj, null, 2) + "\n");
const pinOf = (b) => b.description?.match(/^Commit: ([0-9a-f]{40})$/m)?.[1];
const list = () => JSON.parse(graph("list", "--all", "--json"));
const one = (rows, label, parent) => {
  const found = rows.filter(
    (b) => b.labels?.includes("kind:" + label) && b.parent === parent,
  );
  assert.equal(found.length, 1, label + " for " + parent);
  return found[0];
};
const create = (title, desc, ...args) =>
  graph(
    "create",
    "--silent",
    "--type",
    "task",
    "--title",
    title,
    "--description",
    desc,
    "--no-inherit-labels",
    ...args,
  );
const cp = (title) => {
  const id = create(title, title, "--labels", "kind:checkpoint");
  git("branch", "checkpoint/" + id, "HEAD");
  return id;
};
const events = () =>
  fs.existsSync(path.join(repo, ".git/mugicrew/events.jsonl"))
    ? fs
        .readFileSync(path.join(repo, ".git/mugicrew/events.jsonl"), "utf8")
        .split("\n")
        .filter(Boolean)
        .map(JSON.parse)
    : [];
const profiles =
  '\n[profiles.openai]\nharness = "codex"\n[profiles.openai.env]\nBEADS_DOLT_SERVER_SOCKET = ' +
  JSON.stringify(socket) +
  "\nMUGICREW_CODEX_BEADS_SOCKET = " +
  JSON.stringify(socket) +
  "\nMUGICREW_CODEX_PROJECT_ROOT = " +
  JSON.stringify(repo) +
  '\n[profiles.anthropic]\nharness = "claudecode"\n';
function select(profile) {
  fs.writeFileSync(
    config,
    "[kind_profiles]\ndefault = " + JSON.stringify(profile) + "\n" + profiles,
  );
  const result = mugi("doctor", "profiles");
  assert(result.includes("All session kinds use " + profile + " ("), result);
  console.log(result);
}
let port, server, loop, loopExit;
async function startDB() {
  if (!port) {
    const probe = net.createServer();
    probe.listen(0, "127.0.0.1");
    await once(probe, "listening");
    port = probe.address().port;
    await new Promise((r) => probe.close(r));
  }
  server = spawn(
    dolt,
    [
      "sql-server",
      "--host",
      "127.0.0.1",
      "--port",
      String(port),
      "--socket",
      socket,
      "--data-dir",
      local("db"),
      "--loglevel",
      "error",
    ],
    { cwd: local("db"), env, stdio: "ignore" },
  );
  for (let i = 0; i < 100; i++) {
    assert.equal(server.exitCode, null, "Dolt exited");
    if (fs.existsSync(socket)) return;
    await sleep(100);
  }
  throw Error("private Dolt socket did not appear");
}
async function stopDB() {
  if (server && server.exitCode === null && server.signalCode === null) {
    const stopped = once(server, "exit");
    server.kill("SIGINT");
    await stopped;
  }
  server = null;
}
async function dispatch(label, done) {
  const offset = events().length;
  const log = fs.openSync(local("loop.log"), "a");
  loop = spawn(path.join(tools, "bin/mugicrew"), ["loop"], {
    cwd: repo,
    env,
    stdio: ["ignore", log, log],
  });
  fs.closeSync(log);
  loopExit = once(loop, "exit");
  try {
    const end = Date.now() + 8 * 60000;
    while (Date.now() < end) {
      const rows = events().slice(offset);
      if (done(rows)) break;
      assert(
        !rows.some(
          (r) => r.msg === "session.failed" || r.msg === "effort.failed",
        ),
        label + " failed; inspect private loop log",
      );
      assert.equal(loop.exitCode, null, label + " loop exited early");
      await sleep(150);
    }
    assert(done(events().slice(offset)), label + " timed out");
  } finally {
    if (loop.exitCode === null) loop.kill("SIGINT");
    const [code] = await loopExit;
    loop = null;
    assert.equal(code, 0, "loop drain");
  }
  const rows = events().slice(offset);
  assert(rows.some((e) => e.msg === "loop.draining"));
  assert.equal(rows.at(-1).msg, "loop.stopped");
  assert(
    !rows.some((e) => ["effort.failed", "session.failed"].includes(e.msg)),
    label + " failed",
  );
  return rows;
}
function session(rows, kind, profile, id) {
  for (const msg of ["session.started", "session.ended"]) {
    const hits = rows.filter((e) => e.msg === msg);
    assert.equal(hits.length, 1, msg);
    const e = hits[0];
    assert.equal(e.kind, kind);
    assert.equal(e.profile, profile);
    assert.equal(e.bead, id);
    if (msg === "session.ended") assert.equal(e.exit, 0);
  }
}
async function exercise() {
  console.log("Disposable evidence directory", root);
  git("init", "-b", "fixture");
  fs.writeFileSync(path.join(repo, "greeting.txt"), "Hello\n");
  fs.writeFileSync(
    path.join(repo, ".gitignore"),
    "/.beads/\n/.beads.gate.lock\n",
  );
  fs.mkdirSync(path.join(repo, ".mugicrew"));
  fs.writeFileSync(
    path.join(repo, ".mugicrew/config.toml"),
    'land_strategy = "local"\ngate_command = "sh check.sh"\n',
  );
  fs.copyFileSync(
    new URL("../provider-parity/check.sh", import.meta.url),
    path.join(repo, "check.sh"),
  );
  git("add", ".");
  git("commit", "-m", "Seed disposable cutover fixture");
  const seed = git("rev-parse", "HEAD");
  git("update-ref", "refs/remotes/origin/fixture", seed);
  git(
    "symbolic-ref",
    "refs/remotes/origin/HEAD",
    "refs/remotes/origin/fixture",
  );
  assert.equal(git("remote"), "");
  fs.mkdirSync(path.dirname(config), { recursive: true });
  fs.writeFileSync(path.join(path.dirname(config), "parity-fixture"), "");
  select("openai");
  await startDB();
  fs.mkdirSync(env.BEADS_DIR, { mode: 0o700 });
  const dbfile = path.join(env.BEADS_DIR, "beads.db");
  assert.equal(
    JSON.parse(graph("--db", dbfile, "where", "--json")).path,
    env.BEADS_DIR,
  );
  graph(
    "--db",
    dbfile,
    "init",
    "--server",
    "--external",
    "--server-socket",
    socket,
    "--prefix",
    "seq",
    "--non-interactive",
    "--stealth",
    "--skip-agents",
    "--skip-hooks",
  );
  assert.equal(JSON.parse(graph("where", "--json")).path, env.BEADS_DIR);
  assert.equal(graph("config", "get", "issue_prefix"), "seq");
  assert.deepEqual(list(), []);
  const meta = JSON.parse(
    fs.readFileSync(path.join(env.BEADS_DIR, "metadata.json")),
  );
  delete meta.dolt_server_socket;
  meta.dolt_server_host = "host.docker.internal";
  fs.chmodSync(local("connection"), 0o755);
  save("connection/metadata.json", meta);
  fs.writeFileSync(local("connection/dolt-server.port"), String(port) + "\n");
  const auth = JSON.parse(run("claude", ["auth", "status"]));
  assert(
    auth.loggedIn &&
      auth.authMethod === "claude.ai" &&
      auth.apiProvider === "firstParty",
  );
  assert(["pro", "max", "team", "enterprise"].includes(auth.subscriptionType));
  const guard = {
    claude: {
      authMethod: auth.authMethod,
      provider: auth.apiProvider,
      subscription: auth.subscriptionType,
    },
    negative: [],
  };
  for (const variable of [
    "ANTHROPIC_API_KEY=fixture-invalid-noncredential",
    "ANTHROPIC_BASE_URL=https://invalid.example",
  ]) {
    const test = spawnSync(
      docker,
      [
        ...container.slice(0, -1),
        container.at(-1) + ",readonly",
        "--network",
        "none",
        "-e",
        variable,
        image,
        "timeout",
        "15",
        "claude",
        "-p",
        "--tools",
        "",
        "--strict-mcp-config",
        "routing rejection control",
      ],
      { encoding: "utf8", timeout: 30000 },
    );
    const diagnostic = (test.stdout || "") + (test.stderr || "");
    assert.equal(test.status, 1);
    assert(
      diagnostic.includes("enforceAnthropicSignIn") &&
        diagnostic.includes("does not start"),
      "expected policy refusal",
    );
    guard.negative.push({
      variable: variable.split("=")[0],
      exit: test.status,
      network: "none",
      reason: "enforceAnthropicSignIn: does not start",
    });
  }
  save("routing.json", guard);
  const pending = create("Pending control", "Keep open across cutover.");
  const blocked = create("Blocked control", "Depends on the pending control.");
  graph("dep", "add", blocked, pending);
  const hold = cp("Independent manual checkpoint");
  graph("dep", "add", hold, pending);
  const sentinel = create(
    "Independent manual approval",
    "Commit: " + seed,
    "--labels",
    "kind:approval",
    "--parent",
    hold,
  );
  const target = cp("Update the greeting");
  const build = create(
    "Update greeting.txt",
    "Change only greeting.txt to exactly Hello from MugiCrew followed by a newline. Check with sh check.sh. Commit on the assigned effort branch.",
    "--labels",
    "kind:build",
    "--parent",
    target,
  );
  let approval, reviewId, pin;
  function snapshot(name, landed = false) {
    assert.equal(JSON.parse(graph("where", "--json")).path, env.BEADS_DIR);
    const rows = list(),
      get = (id) => rows.find((b) => b.id === id);
    assert.equal(get(pending).status, "open");
    assert.equal(get(blocked).status, "open");
    const deps = JSON.parse(graph("blocked", "--json")).find(
      (b) => b.id === blocked,
    ).blocked_by;
    assert.deepEqual(deps, [pending]);
    assert.equal(get(sentinel).status, "open");
    assert.equal(pinOf(get(sentinel)), seed);
    assert.equal(get(sentinel).parent, hold);
    assert(!get(sentinel).labels.includes("mode:afk"));
    assert.equal(get(hold).status, "open");
    if (pin) {
      assert.equal(get(build).status, "closed");
      if (!landed) assert.equal(git("rev-parse", "checkpoint/" + target), pin);
    }
    if (approval) {
      assert.equal(pinOf(get(reviewId)), pin);
      assert.equal(pinOf(get(approval)), pin);
      assert.equal(get(approval).status, landed ? "closed" : "open");
      assert(!get(approval).labels.includes("mode:afk"));
    }
    if (!landed) {
      assert.equal(git("rev-parse", "fixture"), seed);
      assert(!rows.some((b) => b.labels?.includes("kind:landing")));
    }
    const state = {
      pending,
      blocked,
      blockedBy: deps,
      independentApproval: sentinel,
      independentPin: seed,
      rows: rows
        .map((b) => ({
          id: b.id,
          parent: b.parent,
          status: b.status,
          labels: b.labels,
          pin: pinOf(b),
          close: b.close_reason,
        }))
        .sort((a, b) => a.id.localeCompare(b.id)),
    };
    save(name + ".json", state);
    return state;
  }
  snapshot("seeded");
  const started = (kind, id) => (rows) =>
    rows.some(
      (e) =>
        e.msg === "session.started" &&
        e.kind === kind &&
        (!id || e.bead === id),
    );
  const first = await dispatch("Codex Build", started("build", build));
  session(first, "build", "openai", build);
  pin = git("rev-parse", "checkpoint/" + target);
  assert(
    first.some(
      (e) => e.msg === "integrate.done" && e.bead === build && e.sha === pin,
    ),
  );
  assert.equal(git("diff", "--name-only", seed, pin), "greeting.txt");
  assert.equal(git("show", pin + ":greeting.txt"), "Hello from MugiCrew");
  const before = snapshot("before-first-switch");
  select("anthropic");
  assert.deepEqual(snapshot("after-first-switch"), before);
  const second = await dispatch(
    "dispatcher checkpoint and Claude Review",
    started("review"),
  );
  const rows = list();
  reviewId = one(rows, "review", target).id;
  approval = one(rows, "approval", target).id;
  session(second, "review", "anthropic", reviewId);
  assert(
    second.some(
      (e) =>
        e.msg === "effort.started" &&
        e.bead === target &&
        e.kind === "checkpoint",
    ),
    "dispatcher did not run checkpoint",
  );
  assert.equal(
    rows.find((b) => b.id === reviewId).close_reason,
    "clean: " + approval,
  );
  const reviewed = snapshot("before-second-switch");
  select("openai");
  assert.deepEqual(snapshot("after-second-switch"), reviewed);
  await stopDB();
  await startDB();
  assert.deepEqual(snapshot("after-restart"), reviewed);
  const next = cp("Later eligible checkpoint");
  const later = create(
    "Write return.txt",
    "Create only return.txt containing Back on Codex and one newline. Verify and commit it on your effort branch.",
    "--labels",
    "kind:build",
    "--parent",
    next,
  );
  const held = create(
    "Future build",
    "Wait for the pending control task.",
    "--labels",
    "kind:build",
    "--parent",
    next,
  );
  graph("dep", "add", held, pending);
  const third = await dispatch("return Codex Build", started("build", later));
  session(third, "build", "openai", later);
  const laterPin = git("rev-parse", "checkpoint/" + next);
  assert(
    third.some(
      (e) =>
        e.msg === "integrate.done" && e.bead === later && e.sha === laterPin,
    ),
  );
  assert.equal(git("show", laterPin + ":return.txt"), "Back on Codex");
  snapshot("before-decision");
  const receipts = events()
    .filter((e) =>
      [
        "session.started",
        "session.ended",
        "loop.draining",
        "loop.stopped",
        "integrate.done",
        "effort.started",
      ].includes(e.msg),
    )
    .map(({ time, msg, kind, bead, profile, sha, exit }) => ({
      time,
      msg,
      kind,
      bead,
      profile,
      sha,
      exit,
    }));
  save("stages.json", receipts);
  console.log(
    JSON.stringify({
      root,
      target,
      build,
      reviewId,
      approval,
      pin,
      next,
      later,
      laterPin,
      pending,
      blocked,
      sentinel,
    }),
  );
  console.log(
    "Claude marked this review clean. The only changed file is greeting.txt. The independent approval stays open. Local fixture Landing will advance only refs/heads/fixture.",
  );
  console.log(git("diff", seed, pin, "--", "greeting.txt"));
  const phrase = "approve " + approval + " " + pin;
  const input = createInterface({
    input: process.stdin,
    output: process.stdout,
  });
  let decision;
  try {
    decision = await input.question(
      "To approve this new fixture commit, type " + phrase + "\n",
    );
  } finally {
    input.close();
  }
  assert.equal(
    decision,
    phrase,
    "no matching human approval; queue remains unlanded",
  );
  snapshot("approved-packet");
  assert.equal(git("rev-parse", "checkpoint/" + target), pin);
  graph("update", approval, "--claim");
  graph(
    "update",
    approval,
    "--description",
    "Commit: " +
      pin +
      "\n\nHuman approved the reviewed single-file greeting change for local fixture Landing.",
  );
  graph("close", approval, "--reason=approved");
  const landingRows = await dispatch("local Landing", (r) =>
    r.some((e) => e.kind === "landing" && e.msg === "effort.ended"),
  );
  assert(!landingRows.some((e) => e.msg === "session.started"));
  const final = list();
  const landing = one(final, "landing", target);
  assert.equal(landing.status, "closed");
  assert.equal(pinOf(landing), pin);
  assert.equal(final.find((b) => b.id === target).status, "closed");
  assert.equal(
    final.filter((b) => b.labels?.includes("kind:landing")).length,
    1,
  );
  const head = git("rev-parse", "fixture");
  assert.notEqual(head, seed);
  assert.equal(
    git("rev-parse", head + "^{tree}"),
    git("rev-parse", pin + "^{tree}"),
  );
  assert.equal(git("remote"), "");
  assert.equal(final.find((b) => b.id === approval).close_reason, "approved");
  snapshot("landed", true);
  save("landing.json", {
    approval,
    pin,
    landing: landing.id,
    fixtureHead: head,
  });
  verifyReceipt(root, image, volume);
  console.log("Local Landing", landing.id, head);
}
try {
  await exercise();
} finally {
  await stopDB();
}
