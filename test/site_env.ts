// Import this first in a test that loads src/readclass.ts: it points the site
// config at test/fixtures/site.json (work profile "workco", Fly apps
// app-prod and app-staging), so the test runs the same in every copy.
import { fileURLToPath } from "node:url";
process.env.BROKER_SITE_CONFIG = fileURLToPath(new URL("./fixtures/site.json", import.meta.url));
