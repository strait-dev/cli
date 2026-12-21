import { serve } from "@strait/ts/serve/netlify";
import { hello } from "../../src/workflows/hello";

// The Strait entry point. Strait calls it with signed requests; the signing
// secret comes from STRAIT_SIGNING_SECRET.
export default serve({ workflows: [hello] });

export const config = { path: "/api/strait" };
