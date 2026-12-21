import { serve } from "@strait/ts/serve/cloudflare";
import { hello } from "./workflows/hello";

// The Strait entry point. Strait calls it with signed requests; the signing
// secret is the STRAIT_SIGNING_SECRET binding (wrangler secret put).
export default serve({ workflows: [hello] });
