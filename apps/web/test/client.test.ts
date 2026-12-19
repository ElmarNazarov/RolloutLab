// RL-FR-26, RL-FR-31: REST problems keep their structured fields so views can show them without
// parsing the detail text.
import { afterEach, describe, expect, it, vi } from "vitest";
import { api, ApiError, problemText } from "@/lib/client";
import { installFakeApi } from "./fakeApi";

afterEach(() => vi.unstubAllGlobals());

describe("api problems", () => {
  it("resolves an empty 204 response to undefined", async () => {
    installFakeApi({ "DELETE /tokens/prn_1": () => ({ status: 204 }) });
    await expect(api("/tokens/prn_1", { method: "DELETE" })).resolves.toBeUndefined();
  });

  it("exposes the problem fields map on ApiError", async () => {
    installFakeApi({
      "GET /projects/demo/bundles/b1": () => ({ status: 409, body: { code: "CONFLICT", detail: "bundle b1 is revoked: leaked", request_id: "r9", fields: { revoked: "leaked" } } }),
    });
    const e = await api("/projects/demo/bundles/b1").catch((x: unknown) => x);
    expect(e).toBeInstanceOf(ApiError);
    const ae = e as ApiError;
    expect(ae.status).toBe(409);
    expect(ae.code).toBe("CONFLICT");
    expect(ae.requestId).toBe("r9");
    expect(ae.fields).toEqual({ revoked: "leaked" });
  });

  it("defaults fields to an empty map and ignores non-string values", async () => {
    installFakeApi({
      "GET /a": () => ({ status: 500, body: { code: "INTERNAL", detail: "x" } }),
      "GET /b": () => ({ status: 409, body: { code: "CONFLICT", detail: "y", fields: { revoked: 7, ok: "v" } } }),
    });
    expect(((await api("/a").catch((x: unknown) => x)) as ApiError).fields).toEqual({});
    expect(((await api("/b").catch((x: unknown) => x)) as ApiError).fields).toEqual({ ok: "v" });
  });

  it("problemText formats code and detail and falls back to String for other errors", () => {
    expect(problemText(new ApiError(409, "CONFLICT", "bundle b1 is revoked: leaked", "r", { revoked: "leaked" }))).toBe("CONFLICT: bundle b1 is revoked: leaked");
    expect(problemText(new Error("boom"))).toBe("Error: boom");
  });
});
