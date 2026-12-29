import { appFetch, isPreview } from "../lib/preview";
import createClient from "openapi-fetch";
import type { paths } from "./schema.gen";

export const api = createClient<paths>(isPreview ? { baseUrl: window.location.origin, fetch: appFetch } : { baseUrl: "" });
