import { testWorkflow } from "@strait/ts/testing";
import { expect, test } from "vitest";
import { hello } from "./hello.js";

test("hello greets by name after its sleep", async () => {
  const run = testWorkflow(hello, { input: { name: "Ada" } });

  await run.drive();
  await run.advance("5s");
  await run.drive();

  expect(run.outcome()).toMatchObject({
    status: "completed",
    output: { greeting: "Hello, Ada! Welcome to Strait." },
  });
});
