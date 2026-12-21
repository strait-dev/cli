import { defineWorkflow } from "@strait/ts";
import { Schema } from "effect";

/**
 * hello: two steps and a sleep. Each step.run result is saved by Strait, so a
 * retry or a restart replays saved results instead of repeating the work.
 */
export const hello = defineWorkflow(
  {
    name: "hello",
    input: Schema.Struct({ name: Schema.String }),
    output: Schema.Struct({ greeting: Schema.String }),
  },
  async ({ name }, step) => {
    const greeting = await step.run("compose", () => `Hello, ${name}!`);
    await step.sleep("pause", "5s");
    const message = await step.run("finish", () => `${greeting} Welcome to Strait.`);
    return { greeting: message };
  },
);
