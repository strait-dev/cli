import { toLambdaHandler } from "@strait/ts/serve/lambda";
import { hello } from "./workflows/hello.js";

// The Strait entry point (API Gateway HTTP API or a function URL, route
// POST /api/strait). The signing secret comes from STRAIT_SIGNING_SECRET.
export const handler = toLambdaHandler({ workflows: [hello] });
