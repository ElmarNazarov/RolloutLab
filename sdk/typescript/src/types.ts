// Mirrors internal/api/openapi.yaml components and schemas/result/campaign-result.v1.schema.json;
// test/openapi-conformance.test.ts fails on any drift. Job state and verdict are separate.
export type CampaignState =
  | "DRAFT" | "VALIDATING" | "WAITING_APPROVAL" | "WAITING_INPUT" | "QUEUED" | "MODELING" | "PLANNING"
  | "PROVISIONING" | "REHEARSING" | "RECOVERY_TESTING" | "VERIFYING" | "PACKAGING" | "COMPLETED"
  | "BUDGET_EXHAUSTED" | "POLICY_DENIED" | "FAILED" | "CANCELLING" | "CANCELLED" | "RETRYING";

export type Verdict =
  | "PENDING" | "TESTED_PASS" | "MODEL_ONLY" | "MODEL_UNSAFE" | "OBSERVED_UNSAFE" | "NO_TESTED_PLAN"
  | "INCONCLUSIVE" | "UNSUPPORTED" | "INFRA_ERROR";

export type RecoveryVerdict =
  | "ROLLBACK_TESTED" | "FORWARD_TESTED" | "RESTORE_TESTED_WITH_DECLARED_LOSS" | "UNSAFE" | "UNKNOWN";

export interface Approvable { resource: string; class: string; digest: string }
export interface MissingInput { kind: string; ref: string; need: string }
export interface Gate { passed: boolean; exitCode: number; mode: string; outcome: string; reason: string }
export interface Summary { selectedCandidate?: string; candidates: number; counterexamples: number; gate: Gate }

export interface Campaign {
  id: string;
  project: string;
  release: string;
  state: CampaignState;
  verdict: Verdict;
  mode: "full" | "model";
  attempt: number;
  pendingApproval?: Approvable[];
  waitingFor?: MissingInput[];
  bundleId?: string;
  resultDigest?: string;
  summary?: Summary;
  createdAt?: string;
  updatedAt?: string;
}

export interface Trial { method: string; status: string; detail?: string }
export interface Recovery { afterSteps: number; verdict: RecoveryVerdict; method?: string; declaredLoss?: string[]; trials?: Trial[] }
export interface Run { purpose: string; status: string; failure?: string; traceRef?: string; firstFailure?: { afterSteps: number; phase: string; invariant: string; detail: string } }

export interface Candidate {
  id: string;
  origin: "model" | "supplied";
  rank?: number;
  actions: string[];
  modelVerdict: string;
  labVerdict: string;
  recovery?: Recovery[];
  runs?: Run[];
  notes?: string[];
  firstIrreversibleIndex?: number;
  modelRecoveryBoundary?: number;
  counterexample?: unknown;
}

export interface Coverage {
  model: string;
  statement: string;
  untested?: string[];
  unsupported?: string[];
  excluded?: MissingInput[];
  gaps?: unknown[];
}

export interface Result {
  resultVersion: string;
  campaignId: string;
  project: string;
  release: string;
  state: CampaignState;
  verdict: Verdict;
  selectedCandidate: string | null;
  candidates: Candidate[];
  coverage: Coverage;
  negativeControl: string;
  gate: Gate;
  digests: Record<string, string>;
  replay?: { matches: boolean; differences?: string[] };
}

export interface Event { campaign: string; project: string; seq: number; type: string; data: unknown; at: string }
export interface Page<T> { items: T[]; nextCursor?: string }
export interface Problem { type: string; title: string; status: number; code: string; detail: string; request_id: string; fields?: Record<string, string> }
/** A project service principal. Token values are never returned after creation. */
export interface ServiceToken {
  id: string;
  kind: string;
  subject: string;
  name: string;
  project?: string;
  scopes?: string[];
  revoked: boolean;
  createdAt: string;
  expiresAt?: string;
}
