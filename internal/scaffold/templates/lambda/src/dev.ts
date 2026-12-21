import { createServer } from "node:http";
import { handler } from "./handler.js";

// Local stand-in for API Gateway, used by `npm run dev` only. It turns each
// HTTP request into an API Gateway v2 event and calls the Lambda handler.
type LambdaReply = { statusCode?: number; headers?: Record<string, string>; body?: string };
const invoke = handler as unknown as (event: unknown, context: unknown) => Promise<LambdaReply>;

const port = Number(process.env["PORT"] ?? 3000);

createServer(async (req, res) => {
  const chunks: Buffer[] = [];
  for await (const chunk of req) {
    chunks.push(chunk as Buffer);
  }
  const url = new URL(req.url ?? "/", "http://localhost");
  const headers: Record<string, string> = {};
  for (const [key, value] of Object.entries(req.headers)) {
    if (value !== undefined) {
      headers[key] = Array.isArray(value) ? value.join(",") : value;
    }
  }

  const event = {
    version: "2.0",
    rawPath: url.pathname,
    rawQueryString: url.search.slice(1),
    headers,
    body: Buffer.concat(chunks).toString("utf8"),
    isBase64Encoded: false,
    requestContext: { http: { method: req.method ?? "GET", path: url.pathname } },
  };

  const reply = await invoke(event, {});
  res.writeHead(reply.statusCode ?? 200, reply.headers);
  res.end(reply.body ?? "");
}).listen(port, () => {
  console.log(`listening on http://localhost:${port}`);
});
