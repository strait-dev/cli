import { toExpressHandler } from "@strait/ts/serve/express";
import express from "express";
import { hello } from "./workflows/hello.js";

const app = express();

// The Strait entry point. Strait signs the raw body, so mount the raw body
// parser on this route and no JSON parser before it. The signing secret comes
// from STRAIT_SIGNING_SECRET.
app.post(
  "/api/strait",
  express.raw({ type: "*/*", limit: "10mb" }),
  toExpressHandler({ workflows: [hello] }),
);

app.get("/healthz", (_req, res) => {
  res.json({ ok: true });
});

const port = Number(process.env["PORT"] ?? 3000);
app.listen(port, () => {
  console.log(`listening on http://localhost:${port}`);
});
