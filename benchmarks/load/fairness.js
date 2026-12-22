// RL-NFR-08 load script (k6): 20 small admitted campaigns across several projects, plus a noisy
// project that bursts beyond its backlog limit. It measures, it does not promise:
//   - per-project queue wait (QUEUED -> first stage, from each campaign's own history) and
//     end-to-end time, and a fairness index over the projects' mean waits (Jain's index, 1 = equal);
//   - overload behaviour: a burst beyond the per-project backlog limit must be refused with
//     HTTP 429, problem code RESOURCE_LIMIT, the queue fields and a Retry-After header, while the
//     admitted campaigns of every project still finish.
// Campaigns run in "model" mode (the smallest real campaign: modelled and planned, no lab).
//
// Run with the pinned image (scripts/bench/fairness.sh does this):
//   docker run --rm --network host -v "$PWD/benchmarks:/bench" -e BASE_URL=... -e TOKEN=... \
//     -e RUN_ID=... -e OUT=/bench/results/fairness.json grafana/k6:2.4.0@sha256:... run /bench/load/fairness.js
// TOKEN is an admin token of the target plane (create projects, start campaigns, approve the
// release's lab roles once per project). It is only sent to BASE_URL and never written to OUT.
import http from 'k6/http';
import { check, fail, sleep } from 'k6';
import exec from 'k6/execution';
import { Counter, Trend } from 'k6/metrics';

const BASE = (__ENV.BASE_URL || 'http://127.0.0.1:8480').replace(/\/$/, '');
const TOKEN = __ENV.TOKEN || '';
const RUN = __ENV.RUN_ID || 'k6';
const PROJECTS = parseInt(__ENV.PROJECTS || '4', 10);
const CAMPAIGNS = parseInt(__ENV.CAMPAIGNS || '20', 10);
const BURST = parseInt(__ENV.BURST || '30', 10);
// Each project needs a registry that declares it: scripts/bench/fairness-registries.sh writes copies of
// the warehouse example as <REGISTRY_ROOT>/<project> (a directory under the plane's registry roots).
const REGISTRY_ROOT = (__ENV.REGISTRY_ROOT || '/registries/fairness').replace(/\/$/, '');
const SPEC = __ENV.SPEC_FILE || 'release.yaml';
const POLL_TIMEOUT_S = parseInt(__ENV.POLL_TIMEOUT_S || '1800', 10);
const POLL_INTERVAL_S = parseFloat(__ENV.POLL_INTERVAL_S || '2');
const OUT = __ENV.OUT || 'fairness.json';
const PROFILE = __ENV.PROFILE || 'unspecified';

// Project ids are fixed (fair-p0.., fair-noisy) so the generated registries match them; RUN_ID only
// scopes idempotency keys, so a re-run against the same plane reuses the projects.
const projects = Array.from({ length: PROJECTS }, (_, i) => `fair-p${i}`);
const noisy = 'fair-noisy';
const TERMINAL = ['COMPLETED', 'BUDGET_EXHAUSTED', 'POLICY_DENIED', 'FAILED', 'CANCELLED'];

const queueWait = new Trend('queue_wait', true);
const endToEnd = new Trend('end_to_end', true);
const admitted = new Counter('admitted');
const completed = new Counter('completed');
const notCompleted = new Counter('not_completed');
const burstCompleted = new Counter('burst_completed');
const burstAdmitted = new Counter('burst_admitted');
const burstRejected = new Counter('burst_rejected');
const burstBadRefusal = new Counter('burst_bad_refusal');
const burstOther = new Counter('burst_other');

const thresholds = {
  checks: ['rate==1.0'],
  http_req_failed: ['rate==0'], // 429 on burst submissions is expected and not a failure
  burst_rejected: ['count>0'], // overload must be visible as 429, not as an unbounded queue
  burst_bad_refusal: ['count==0'],
  not_completed: ['count==0'],
};
// Submetric thresholds make the per-project trends appear in the summary (handleSummary).
for (const p of projects.concat([noisy])) {
  thresholds[`queue_wait{project:${p}}`] = ['max>=0'];
  thresholds[`end_to_end{project:${p}}`] = ['max>=0'];
}

// HOSTS="name=ip,..." pins host names (e.g. a TLS name served through a local port-forward).
const hosts = {};
for (const pair of (__ENV.HOSTS || '').split(',').filter(Boolean)) {
  const [name, ip] = pair.split('=');
  hosts[name] = ip;
}

export const options = {
  hosts,
  setupTimeout: '10m',
  teardownTimeout: '1m',
  summaryTrendStats: ['avg', 'min', 'med', 'max', 'p(95)', 'count'],
  thresholds,
  scenarios: {
    fair: { executor: 'per-vu-iterations', vus: CAMPAIGNS, iterations: 1, exec: 'fair', maxDuration: `${POLL_TIMEOUT_S + 120}s` },
    burst: { executor: 'per-vu-iterations', vus: BURST, iterations: 1, exec: 'burst', maxDuration: `${POLL_TIMEOUT_S + 120}s` },
  },
};

function headers(extra) {
  return { headers: Object.assign({ Authorization: `Bearer ${TOKEN}`, 'Content-Type': 'application/json' }, extra || {}) };
}

function api(method, path, body, extra, params) {
  return http.request(method, `${BASE}/v1${path}`, body === undefined ? null : JSON.stringify(body), Object.assign(headers(extra), params || {}));
}

function waitTerminal(project, id) {
  const deadline = Date.now() + POLL_TIMEOUT_S * 1000;
  while (Date.now() < deadline) {
    const r = api('GET', `/projects/${project}/campaigns/${id}`, undefined, { tags: { name: 'GET campaign' } });
    if (r.status === 200) {
      const c = r.json();
      if (TERMINAL.includes(c.state)) {
        return c;
      }
    }
    sleep(POLL_INTERVAL_S);
  }
  return null;
}

// Queue wait from the campaign's own history: last entry into QUEUED -> the next transition.
function waitMs(c) {
  const h = c.history || [];
  for (let i = h.length - 1; i >= 0; i--) {
    if (h[i].to === 'QUEUED' && i + 1 < h.length) {
      return Date.parse(h[i + 1].at) - Date.parse(h[i].at);
    }
  }
  return null;
}

function e2eMs(c) {
  return Date.parse(c.updatedAt) - Date.parse(c.createdAt);
}

function start(project, release, key, params) {
  return http.post(
    `${BASE}/v1/projects/${project}/releases/${release}/campaigns`,
    JSON.stringify({ mode: 'model' }),
    Object.assign(headers({ 'Idempotency-Key': key }), params || {}),
  );
}

export function setup() {
  if (!TOKEN) {
    fail('TOKEN is required');
  }
  const releases = {};
  const warm = [];
  for (const p of projects.concat([noisy])) {
    const pr = api('POST', '/projects', { id: p, name: `RL-NFR-08 ${p}`, registryPath: `${REGISTRY_ROOT}/${p}` }, undefined, {
      responseCallback: http.expectedStatuses(201, 409), // 409: the project exists from an earlier run
    });
    if (pr.status !== 201 && pr.status !== 409) {
      fail(`create project ${p}: ${pr.status} ${pr.body}`);
    }
    const rr = api('POST', `/projects/${p}/releases`, { specFile: SPEC });
    if (rr.status !== 201) {
      fail(`create release in ${p}: ${rr.status} ${rr.body}`);
    }
    releases[p] = rr.json().id;
    // One warm-up campaign per project carries the release's approvals; it is not measured.
    const sr = start(p, releases[p], `warmup-${RUN}`);
    if (sr.status !== 201 && sr.status !== 200) {
      fail(`warm-up campaign in ${p}: ${sr.status} ${sr.body}`);
    }
    const c = sr.json();
    for (const a of c.pendingApproval || []) {
      const ar = api('POST', `/projects/${p}/campaigns/${c.id}/approvals`, { resource: a.resource, digest: a.digest });
      if (ar.status !== 200) {
        fail(`approve ${a.resource} in ${p}: ${ar.status} ${ar.body}`);
      }
    }
    warm.push([p, c.id]);
  }
  for (const [p, id] of warm) {
    const c = waitTerminal(p, id);
    if (!c) {
      fail(`warm-up campaign ${id} in ${p} did not finish`);
    }
  }
  return { releases, startedAt: new Date().toISOString() };
}

function measure(project, c, tags, burstRun) {
  if (!c) {
    notCompleted.add(1, tags);
    return;
  }
  const w = waitMs(c);
  if (w !== null) {
    queueWait.add(w, tags);
  }
  endToEnd.add(e2eMs(c), tags);
  if (c.state === 'COMPLETED') {
    (burstRun ? burstCompleted : completed).add(1, tags);
  } else {
    notCompleted.add(1, tags);
  }
  check(c, { 'admitted campaign completed': (x) => x.state === 'COMPLETED' }, tags);
}

// 20 campaigns spread round-robin over the projects, submitted at once.
export function fair(data) {
  const i = exec.scenario.iterationInTest;
  const project = projects[i % projects.length];
  const tags = { project };
  const r = start(project, data.releases[project], `fair-${RUN}-${i}`);
  if (!check(r, { 'fair submission admitted (201)': (x) => x.status === 201 }, tags)) {
    console.error(`fair submission ${i} to ${project}: ${r.status} ${r.body}`);
    notCompleted.add(1, tags);
    return;
  }
  admitted.add(1, tags);
  const c = r.json();
  measure(project, waitTerminal(project, c.id), tags, false);
}

// The noisy project bursts BURST submissions at once, beyond its backlog limit.
export function burst(data) {
  const i = exec.scenario.iterationInTest;
  const tags = { project: noisy };
  const r = start(noisy, data.releases[noisy], `burst-${RUN}-${i}`, { responseCallback: http.expectedStatuses(200, 201, 429) });
  if (r.status === 201) {
    burstAdmitted.add(1, tags);
    measure(noisy, waitTerminal(noisy, r.json().id), tags, true);
    return;
  }
  if (r.status === 429) {
    burstRejected.add(1, tags);
    let p = {};
    try {
      p = r.json();
    } catch (e) {
      p = {};
    }
    const f = p.fields || {};
    const ok =
      p.code === 'RESOURCE_LIMIT' &&
      String(r.headers['Content-Type'] || '').startsWith('application/problem+json') &&
      f.queueLimit !== undefined &&
      f.queued !== undefined &&
      f.running !== undefined &&
      parseInt(r.headers['Retry-After'] || '0', 10) > 0;
    if (!ok) {
      burstBadRefusal.add(1, tags);
    }
    check(r, { 'overload refusal carries queue status': () => ok }, tags);
    return;
  }
  burstOther.add(1, tags);
  check(r, { 'burst submission is 201 or 429': () => false }, tags);
  console.error(`burst submission ${i}: ${r.status} ${r.body}`);
}

function metricValues(data, name, project) {
  const m = data.metrics[`${name}{project:${project}}`];
  return m ? m.values : null;
}

function counterFor(data, name) {
  const m = data.metrics[name];
  return m ? m.values.count : 0;
}

// Jain's fairness index over positive per-project values: (sum x)^2 / (n * sum x^2); 1 = equal.
function jain(xs) {
  if (xs.length === 0) {
    return null;
  }
  const s = xs.reduce((a, b) => a + b, 0);
  const s2 = xs.reduce((a, b) => a + b * b, 0);
  return s2 === 0 ? 1 : (s * s) / (xs.length * s2);
}

export function handleSummary(data) {
  const per = projects.concat([noisy]).map((p) => {
    const w = metricValues(data, 'queue_wait', p);
    const e = metricValues(data, 'end_to_end', p);
    return {
      project: p,
      noisy: p === noisy,
      measuredCampaigns: w ? w.count : 0,
      queueWaitMs: w ? { avg: w.avg, med: w.med, p95: w['p(95)'], max: w.max } : null,
      endToEndMs: e ? { avg: e.avg, med: e.med, p95: e['p(95)'], max: e.max } : null,
    };
  });
  const fairMeans = per.filter((x) => !x.noisy && x.queueWaitMs).map((x) => x.queueWaitMs.avg);
  const allMeans = per.filter((x) => x.queueWaitMs).map((x) => x.queueWaitMs.avg);
  const thresholdsOk = Object.values(data.metrics).every((m) => !m.thresholds || Object.values(m.thresholds).every((t) => t.ok));
  const doc = {
    requirement: 'RL-NFR-08',
    profile: PROFILE,
    runId: RUN,
    generatedAt: new Date().toISOString(),
    startedAt: data.setup_data ? data.setup_data.startedAt : null,
    mode: 'model',
    projects: PROJECTS,
    campaigns: CAMPAIGNS,
    admitted: counterFor(data, 'admitted'),
    completed: counterFor(data, 'completed'),
    notCompleted: counterFor(data, 'not_completed'),
    perProject: per,
    fairness: {
      metric: "Jain's index over per-project mean queue wait (1 = equal waits)",
      jainIndexFairProjects: jain(fairMeans),
      jainIndexAllProjects: jain(allMeans),
      maxToMinMeanWaitFairProjects: fairMeans.length && Math.min(...fairMeans) > 0 ? Math.max(...fairMeans) / Math.min(...fairMeans) : null,
    },
    overload: {
      project: noisy,
      burst: BURST,
      admitted: counterFor(data, 'burst_admitted'),
      rejected429: counterFor(data, 'burst_rejected'),
      admittedCompleted: counterFor(data, 'burst_completed'),
      refusalsWithoutQueueStatus: counterFor(data, 'burst_bad_refusal'),
      otherStatuses: counterFor(data, 'burst_other'),
    },
    http: {
      requests: counterFor(data, 'http_reqs'),
      failedRate: data.metrics.http_req_failed ? data.metrics.http_req_failed.values.rate : null,
    },
    checksPassRate: data.metrics.checks ? data.metrics.checks.values.rate : null,
    thresholdsOk,
  };
  const out = {};
  out[OUT] = JSON.stringify(doc, null, 2) + '\n';
  out.stdout = `RL-NFR-08 fairness: admitted ${doc.admitted}, completed ${doc.completed}, Jain(fair) ${doc.fairness.jainIndexFairProjects}, burst 429s ${doc.overload.rejected429}/${BURST}, thresholds ok ${thresholdsOk}\n`;
  return out;
}
