import { serve } from "@strait/ts/serve/vercel";
import { hello } from "../../../src/workflows/hello";

// The Strait entry point. Strait calls it with signed requests; the signing
// secret comes from STRAIT_SIGNING_SECRET.
export const { POST } = serve({ workflows: [hello] });
