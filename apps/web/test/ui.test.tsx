// RL-FR-31, RL-NFR-18, RL-T-27: EN/RU parity, verdict tones never upgrade unknown, matrix semantics.
import { render, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { I18nProvider } from "@/components/I18n";
import { Matrix } from "@/components/Matrix";
import { Verdict } from "@/components/Verdict";
import { en, ru, verdictTone } from "@/lib/i18n";

describe("i18n", () => {
  it("has the same keys in English and Russian, none empty", () => {
    expect(Object.keys(ru).sort()).toEqual(Object.keys(en).sort());
    for (const v of Object.values(ru)) expect(v.length).toBeGreaterThan(0);
  });
  it("never calls a result safe", () => {
    for (const v of [...Object.values(en), ...Object.values(ru)]) expect(v.toLowerCase()).not.toMatch(/\bsafe\b|безопасн/);
  });
});

describe("Verdict", () => {
  it("only TESTED_PASS and tested recovery are pass-toned", () => {
    const pass = Object.entries(verdictTone).filter(([, tone]) => tone === "pass").map(([k]) => k).sort();
    expect(pass).toEqual(["FORWARD_TESTED", "ROLLBACK_TESTED", "TESTED_PASS"]);
    render(<Verdict value="MODEL_ONLY" />);
    expect(screen.getByText("MODEL_ONLY").dataset.tone).toBe("unknown");
  });
  it("unknown codes are not pass", () => {
    render(<Verdict value="SOMETHING_NEW" />);
    expect(screen.getByText("SOMETHING_NEW").dataset.tone).toBe("unknown");
  });
});

describe("Matrix", () => {
  it("renders a captioned table with row headers, selected marker and first failure", () => {
    render(
      <I18nProvider lang="ru">
        <Matrix
          selected="cand-01"
          candidates={[
            { id: "cand-01", origin: "model", actions: ["deploy:api@v2"], modelVerdict: "MODEL_PASS", labVerdict: "TESTED_PASS", recovery: [{ afterSteps: 2, verdict: "ROLLBACK_TESTED" }] },
            { id: "pr-author", origin: "supplied", actions: ["migrate:m3"], modelVerdict: "MODEL_UNSAFE", labVerdict: "OBSERVED_UNSAFE",
              runs: [{ purpose: "supplied", status: "FAIL", firstFailure: { afterSteps: 3, phase: "mixed", invariant: "no-server-errors-v1", detail: "6/6" } }] },
          ]}
        />
      </I18nProvider>,
    );
    const table = screen.getByRole("table");
    expect(within(table).getByText("Матрица кандидатов")).toBeTruthy();
    const rows = within(table).getAllByRole("row");
    expect(rows[1]!.getAttribute("aria-current")).toBe("true");
    expect(within(table).getByText("no-server-errors-v1")).toBeTruthy();
    expect(within(table).getAllByRole("rowheader")).toHaveLength(2);
  });
});
