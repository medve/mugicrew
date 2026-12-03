// Read completed fixture artifacts, never a live queue. The only volume read
// is the one synthetic Review transcript. Only counts leave its container.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { execFileSync } from "node:child_process";

export function verifyReceipt(root, image, volume) {
  const json = (file) => JSON.parse(fs.readFileSync(path.join(root, file)));
  const lines = (file) =>
    fs
      .readFileSync(path.join(root, file), "utf8")
      .trim()
      .split("\n")
      .map(JSON.parse);
  const repo = path.join(root, "repo");
  const landing = json("landing.json");
  const events = lines("repo/.git/mugicrew/events.jsonl");
  const sessions = lines("repo/.git/mugicrew/sessions.jsonl");
  const stages = sessions.filter((e) => e.msg === "session.ended");
  assert.deepEqual(
    stages.map((e) => [e.kind, e.profile, e.exit]),
    [
      ["build", "openai", 0],
      ["review", "anthropic", 0],
      ["build", "openai", 0],
    ],
  );
  const [build, review, later] = stages;
  assert.equal(review.parent, build.parent);
  const starts = events.filter((e) => e.msg === "session.started");
  assert.deepEqual(
    starts.map((e) => e.session),
    stages.map((e) => e.session),
  );
  assert.deepEqual(
    lines("provider-launches.jsonl").map((e) => e.Branch),
    [build, later].map((e) => "effort/" + e.bead),
  );
  // One guarded Claude auth status preflight and one actual Review.
  assert.deepEqual(
    lines("review-launches.jsonl").map((e) => [e.Cwd, e.Branch]),
    [
      [repo, "fixture"],
      [repo, "fixture"],
    ],
  );
  assert.equal(
    events.filter((e) => e.kind === "landing" && e.msg === "effort.started")
      .length,
    1,
  );
  assert(
    events.some((e) => e.bead === landing.landing && e.msg === "gate.passed"),
  );
  assert(
    events.some(
      (e) =>
        e.bead === landing.landing &&
        e.msg === "land.done" &&
        e.sha === landing.fixtureHead,
    ),
  );
  assert.match(review.session, /^[0-9a-f-]{36}$/);
  assert.match(landing.pin, /^[0-9a-f]{40}$/);
  assert.match(review.parent, /^seq-[a-z0-9]+$/);
  const transcript =
    "/home/worker/.claude/projects/" +
    repo.replace(/[^a-zA-Z0-9]/g, "-") +
    "/" +
    review.session +
    ".jsonl";
  const filter = `use strict;
use JSON::PP;
my ($file,$pin,$branch)=@ARGV;
open my $input,"<",$file or die "fixture review transcript missing";
my $reads=0;
while(<$input>){
  my $r=decode_json($_);
  next unless ref($r->{message}{content}) eq "ARRAY";
  for my $tool (@{$r->{message}{content}}){
    next unless $tool->{type} eq "tool_use" && $tool->{name} eq "Bash";
    my $cmd=$tool->{input}{command} // "";
    ++$reads if $cmd =~ /\\bgit\\b[^\\n]*\\b(?:diff|show)\\b/ && (index($cmd,$pin)>=0 || index($cmd,$branch)>=0);
  }
}
print "$reads\\n";`;
  const reads = Number(
    execFileSync(
      "docker",
      [
        "run",
        "--rm",
        "-i",
        "--network",
        "none",
        "--read-only",
        "--mount",
        "type=volume,source=" + volume + ",target=/home/worker,readonly",
        image,
        "perl",
        "-",
        transcript,
        landing.pin,
        "checkpoint/" + review.parent,
      ],
      { input: filter, encoding: "utf8", timeout: 30000 },
    ),
  );
  assert(reads > 0, "no recorded Git diff/show of the reviewed checkpoint");
  const rows = json("landed.json").rows;
  const pins = stages.map((e) =>
    e.kind === "review"
      ? rows.find((b) => b.id === e.bead).pin
      : events.find(
          (r) => r.msg === "integrate.done" && r.bead === e.bead && r.sha,
        )?.sha,
  );
  assert.equal(pins[0], landing.pin);
  assert.equal(pins[1], landing.pin);
  assert.match(pins[2], /^[0-9a-f]{40}$/);
  const seeded = json("seeded.json");
  for (const name of [
    "before-first-switch",
    "after-first-switch",
    "before-second-switch",
    "after-second-switch",
    "after-restart",
    "before-decision",
    "landed",
  ]) {
    const snap = json(name + ".json");
    for (const id of [
      seeded.pending,
      seeded.blocked,
      seeded.independentApproval,
    ]) {
      assert.deepEqual(
        snap.rows.find((b) => b.id === id),
        seeded.rows.find((b) => b.id === id),
        name + " " + id,
      );
    }
    assert.deepEqual(snap.blockedBy, [seeded.pending]);
  }
  assert.deepEqual(
    json("before-first-switch.json"),
    json("after-first-switch.json"),
  );
  assert.deepEqual(
    json("before-second-switch.json"),
    json("after-second-switch.json"),
  );
  assert.deepEqual(
    json("after-second-switch.json"),
    json("after-restart.json"),
  );
  assert.equal(events.filter((e) => e.msg === "loop.draining").length, 4);
  assert.equal(events.filter((e) => e.msg === "loop.stopped").length, 4);
  const receipt = {
    controls: {
      pending: seeded.pending,
      blocked: seeded.blocked,
      independentApproval: seeded.independentApproval,
      independentPin: seeded.independentPin,
    },
    routing: json("routing.json"),
    stages: stages.map((e, i) => ({
      task: e.bead,
      kind: e.kind,
      profile: e.profile,
      session: e.session,
      exit: e.exit,
      pin: pins[i],
    })),
    reviewGitReads: reads,
    landing,
  };
  fs.writeFileSync(
    path.join(root, "receipt.json"),
    JSON.stringify(receipt, null, 2) + "\n",
  );
  return receipt;
}
