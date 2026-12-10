// Tests for src/lib/transfer.ts; run with npm test.
import { test } from "node:test";
import assert from "node:assert/strict";
import {
  activeStep,
  headline,
  installSteps,
  type TransferView,
} from "../src/lib/transfer.ts";

const view = (over: Partial<TransferView>): TransferView => ({
  transfer: {
    id: "t",
    server_id: "s",
    kind: "move",
    source_id: "",
    from_node: "a",
    to_node: "b",
    status: "running",
    error: "",
    created_at: "",
    finished_at: null,
  },
  running: true,
  report: {
    steps: [
      { id: "stop", label: "Stop the server", status: "done" },
      {
        id: "send",
        label: "Send the files",
        status: "active",
        progress: { done: 5, total: 10, unit: "bytes", rate: 2 },
      },
      { id: "start", label: "Start", status: "pending" },
    ],
    warnings: null,
  },
  ...over,
});

test("steps in the install shape", () => {
  const s = installSteps(view({}).report!.steps);
  assert.equal(s.length, 3);
  assert.equal(s[0].progress, -1);
  assert.equal(s[0].unit, undefined);
  assert.deepEqual(
    [s[1].done, s[1].total, s[1].unit, s[1].rate],
    [5, 10, "bytes", 2],
  );
  assert.deepEqual(installSteps(null), []);
});

test("headline and active step", () => {
  assert.equal(headline(view({})), "Moving");
  assert.equal(activeStep(view({}))?.id, "send");
  const failed = view({ running: false });
  failed.transfer!.status = "failed";
  failed.transfer!.kind = "refresh";
  assert.equal(headline(failed), "Refresh failed");
  assert.equal(headline(null), "");
  assert.equal(activeStep(null), null);
});
