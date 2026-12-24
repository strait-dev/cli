import { toCloudflareHandler } from "@strait/ts/serve/cloudflare";
import { hello } from "./workflows/hello";

// The Strait entry point. Strait calls it with signed requests; the signing
// secret is the STRAIT_SIGNING_SECRET binding (wrangler secret put).
type Env = { readonly STRAIT_SIGNING_SECRET: string };

export default toCloudflareHandler((env: Env) => ({
  workflows: [hello],
  signingSecret: env.STRAIT_SIGNING_SECRET,
}));
