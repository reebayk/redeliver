import { useCallback, useEffect, useState } from 'react';
import type { DemoRunResponse, PlanFault, Preset, TimelineEvent } from './types';

type HealthState = 'checking' | 'online' | 'offline';
type RunPhase = 'idle' | 'buggy' | 'cooldown' | 'fixed';

class HttpError extends Error {
  status: number;
  retryAfterSec: number;

  constructor(message: string, status: number, retryAfterSec = 0) {
    super(message);
    this.status = status;
    this.retryAfterSec = retryAfterSec;
  }
}

async function runPresetRequest(preset: Preset): Promise<DemoRunResponse> {
  const res = await fetch('/demo/run', {
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify({ preset }),
  });
  if (!res.ok) {
    const body = (await res.json().catch(() => ({}))) as { error?: string };
    const retryAfterHeader = Number.parseInt(res.headers.get('Retry-After') ?? '', 10);
    const retryAfterSec = Number.isFinite(retryAfterHeader) && retryAfterHeader > 0 ? retryAfterHeader : 0;
    throw new HttpError(body.error ?? `Request failed (HTTP ${res.status})`, res.status, retryAfterSec);
  }
  return res.json() as Promise<DemoRunResponse>;
}

const wait = (ms: number) => new Promise<void>((resolve) => window.setTimeout(resolve, ms));

function formatTime(raw: string): string {
  if (!raw) return 'not sent';
  const match = raw.match(/T(\d{2}:\d{2}:\d{2})(\.\d{1,3})?/);
  if (!match) return raw;
  return `${match[1]}${match[2] ?? ''}Z`;
}

function formatFault(f: PlanFault): string {
  switch (f.type) {
    case 'duplicate':
      return `${f.concurrent ? 'concurrent dup' : 'seq dup'} ${f.event_id} ×${f.copies ?? 1}`;
    case 'delay':
      return `delay ${f.event_id} ${f.delay_ms ?? 0}ms`;
    case 'reorder':
      return `reorder ${f.event_id} ↔ ${f.swap_with ?? ''}`;
    case 'drop_request':
      return `drop_request ${f.event_id} #${f.attempt ?? 1}`;
    case 'drop_response':
      return `drop_response ${f.event_id} #${f.attempt ?? 1}`;
    default:
      return `${f.type} ${f.event_id}`;
  }
}

type AnnotatedEvent = {
  event: TimelineEvent;
  duplicateShipmentNumber: number;
};

function annotateTimeline(events: TimelineEvent[]): AnnotatedEvent[] {
  const shipmentsByOrder = new Map<string, number>();
  return events.map((event) => {
    let duplicateShipmentNumber = 0;
    if (event.kind === 'effect_delivery' && event.effect === 'shipment' && !event.deduplicated && event.order_id) {
      const next = (shipmentsByOrder.get(event.order_id) ?? 0) + 1;
      shipmentsByOrder.set(event.order_id, next);
      if (next > 1) duplicateShipmentNumber = next;
    }
    return { event, duplicateShipmentNumber };
  });
}

function PresetCard({
  preset,
  result,
  running,
  error,
}: {
  preset: Preset;
  result?: DemoRunResponse;
  running: boolean;
  error: string;
}) {
  const isBuggy = preset === 'buggy';
  const annotated = result ? annotateTimeline(result.timeline) : [];

  return (
    <article className={`preset-card preset-${preset}`}>
      <header className="preset-header">
        <div>
          <span className={`preset-tag tag-${preset}`}>{isBuggy ? 'BUGGY' : 'FIXED'}</span>
          <h2>{isBuggy ? 'Check-then-act handler' : 'Transactional + outbox'}</h2>
          <p className="muted">
            {isBuggy
              ? 'Reads processed_events before sending effects with no Idempotency-Key.'
              : 'Claims events inside a DB transaction and sends effects with Idempotency-Key.'}
          </p>
        </div>
        <div className="status-slot">
          {running && <span className="pill pill-running">Running…</span>}
          {!running && result && (
            <span className={`pill ${result.passed ? 'pill-pass' : 'pill-fail'}`}>
              {result.passed ? 'PASS' : 'FAIL'}
            </span>
          )}
          {!running && !result && <span className="pill pill-idle">Idle</span>}
        </div>
      </header>

      {error && (
        <p className="inline-alert" role="alert">
          {error}
        </p>
      )}

      {!result && !running && !error && (
        <p className="empty-state">No experiment run yet. Click “Run Comparison” to test this store.</p>
      )}

      {result && (
        <>
          <div className="metrics-grid">
            <div className={`metric ${result.summary.duplicate_shipments > 0 ? 'metric-danger' : ''}`}>
              <span className="metric-label">Duplicate Shipments</span>
              <strong className="metric-value">{result.summary.duplicate_shipments}</strong>
            </div>
            <div className="metric">
              <span className="metric-label">Total Deliveries</span>
              <strong className="metric-value">{result.summary.total_deliveries}</strong>
            </div>
            <div className="metric">
              <span className="metric-label">Unique Effects</span>
              <strong className="metric-value">{result.summary.unique_effects}</strong>
            </div>
            <div className={`metric ${result.summary.failed_rules > 0 ? 'metric-danger' : ''}`}>
              <span className="metric-label">Failed Rules</span>
              <strong className="metric-value">{result.summary.failed_rules}</strong>
            </div>
          </div>

          <div className="meta-row">
            <span>Seed <code>{result.seed}</code></span>
            <span>Events sent: <strong>{result.summary.events_sent}</strong></span>
            <span>Shipments: <strong>{result.summary.shipment_count}</strong></span>
            <span>Receipts: <strong>{result.summary.receipt_count}</strong></span>
            <span>Deduped at sink: <strong>{result.summary.duplicate_deliveries}</strong></span>
          </div>

          {result.summary.duplicate_shipments > 0 && (
            <div className="dup-banner" role="alert">
              <strong>Duplicate shipment detected:</strong> {result.summary.duplicate_shipments} extra shipment
              {result.summary.duplicate_shipments === 1 ? '' : 's'} left the store for the same order.
            </div>
          )}

          <section className="sub-section">
            <h3>Reliability Rules</h3>
            <ul className="rules-list">
              {result.rule_results.map((r) => (
                <li key={`${r.rule_index}-${r.type}`} className={r.passed ? 'rule-pass' : 'rule-fail'}>
                  <span className={`badge ${r.passed ? 'badge-pass' : 'badge-fail'}`}>
                    {r.passed ? 'PASS' : 'FAIL'}
                  </span>
                  <div>
                    <code className="rule-type">
                      rules[{r.rule_index}] {r.type}
                    </code>
                    <p>{r.message}</p>
                  </div>
                </li>
              ))}
            </ul>
          </section>

          {result.faults.length > 0 && (
            <section className="sub-section">
              <h3>Injected Faults ({result.faults.length})</h3>
              <div className="fault-chips">
                {result.faults.map((f) => (
                  <span key={f.id} className={`fault-chip ${f.concurrent ? 'fault-concurrent' : ''}`}>
                    {formatFault(f)}
                  </span>
                ))}
              </div>
            </section>
          )}

          <section className="sub-section">
            <h3>Event Timeline ({annotated.length})</h3>
            <ol className="timeline">
              {annotated.map(({ event, duplicateShipmentNumber }, idx) => (
                <li
                  key={`${event.kind}-${idx}`}
                  className={`tl-row tl-${event.kind} ${
                    duplicateShipmentNumber > 0 ? 'tl-duplicate-shipment' : ''
                  } ${event.kind === 'rule_result' && event.passed === false ? 'tl-rule-fail' : ''}`}
                >
                  <span className="tl-time" title={event.timestamp || 'Attempt dropped before sending'}>
                    {formatTime(event.timestamp)}
                  </span>
                  <div className="tl-body">
                    {event.kind === 'webhook_attempt' && (
                      <>
                        <div className="tl-title">
                          <span className="tl-kind">Webhook</span>
                          <code>{event.event_id}</code>
                          {event.copy_index ? <span className="badge badge-neutral">copy #{event.copy_index}</span> : null}
                          {event.concurrent_group ? (
                            <span className="badge badge-warn">concurrent {event.concurrent_group}</span>
                          ) : null}
                          <span className="muted">attempt #{event.attempt}</span>
                        </div>
                        <div className="tl-detail">
                          {event.status_code ? (
                            <span>
                              HTTP {event.status_code}
                              {event.duration_ms !== undefined ? ` · ${event.duration_ms}ms` : ''}
                            </span>
                          ) : null}
                          {event.message ? <span className="tl-error">{event.message}</span> : null}
                        </div>
                      </>
                    )}

                    {event.kind === 'effect_delivery' && (
                      <>
                        <div className="tl-title">
                          <span className="tl-kind">Effect</span>
                          <strong>{event.effect}</strong>
                          <code>{event.order_id}</code>
                          {duplicateShipmentNumber > 0 && (
                            <span className="badge badge-fail">DUPLICATE SHIPMENT #{duplicateShipmentNumber}</span>
                          )}
                          {event.deduplicated && <span className="badge badge-neutral">deduplicated</span>}
                        </div>
                        <div className="tl-detail">
                          <span>
                            Idempotency-Key:{' '}
                            <code>{event.idempotency_key ? event.idempotency_key : 'none (missing)'}</code>
                          </span>
                        </div>
                      </>
                    )}

                    {event.kind === 'rule_result' && (
                      <div className="tl-title">
                        <span className={`badge ${event.passed ? 'badge-pass' : 'badge-fail'}`}>
                          {event.passed ? 'PASS' : 'FAIL'}
                        </span>
                        <code>{event.rule_type}</code>
                        <span className="tl-msg">{event.message}</span>
                      </div>
                    )}
                  </div>
                </li>
              ))}
            </ol>
          </section>
        </>
      )}
    </article>
  );
}

export function DemoDashboard() {
  const [health, setHealth] = useState<HealthState>('checking');
  const [phase, setPhase] = useState<RunPhase>('idle');
  const [notice, setNotice] = useState('');
  const [globalError, setGlobalError] = useState('');
  const [cooldownLeft, setCooldownLeft] = useState(0);
  const [results, setResults] = useState<{ buggy?: DemoRunResponse; fixed?: DemoRunResponse }>({});
  const [errors, setErrors] = useState<{ buggy: string; fixed: string }>({ buggy: '', fixed: '' });

  const checkHealth = useCallback(async () => {
    setHealth('checking');
    try {
      const res = await fetch('/demo/health');
      if (!res.ok) throw new Error('unhealthy');
      const data = (await res.json()) as { ok?: boolean };
      setHealth(data.ok ? 'online' : 'offline');
    } catch {
      setHealth('offline');
    }
  }, []);

  useEffect(() => {
    void checkHealth();
  }, [checkHealth]);

  useEffect(() => {
    if (cooldownLeft <= 0) return;
    const id = window.setTimeout(() => setCooldownLeft((s) => Math.max(0, s - 1)), 1000);
    return () => window.clearTimeout(id);
  }, [cooldownLeft]);

  const busy = phase !== 'idle';
  const activeSeed = results.buggy?.seed ?? results.fixed?.seed;

  const runWithCooldownRetry = async (preset: Preset, maxRetries: number): Promise<DemoRunResponse> => {
    for (let attempt = 0; attempt <= maxRetries; attempt++) {
      try {
        return await runPresetRequest(preset);
      } catch (err) {
        if (err instanceof HttpError && err.status === 429 && attempt < maxRetries) {
          const waitSec = err.retryAfterSec || 2;
          setCooldownLeft(waitSec);
          setNotice(`Server cooling down — retrying ${preset.toUpperCase()} in ${waitSec}s…`);
          await wait(waitSec * 1000 + 150);
          setNotice('');
          continue;
        }
        throw err;
      }
    }
    throw new Error('Request retry limit reached');
  };

  const runSingle = async (preset: Preset) => {
    if (busy) return;
    setGlobalError('');
    setNotice('');
    setErrors((prev) => ({ ...prev, [preset]: '' }));
    setPhase(preset);
    try {
      const data = await runPresetRequest(preset);
      setResults((prev) => ({ ...prev, [preset]: data }));
      setCooldownLeft(2);
    } catch (err) {
      if (err instanceof HttpError && err.status === 429) {
        const waitSec = err.retryAfterSec || 2;
        setCooldownLeft(waitSec);
        setErrors((prev) => ({
          ...prev,
          [preset]: `Runner busy or cooling down (HTTP 429). Please retry in ${waitSec}s.`,
        }));
      } else {
        setErrors((prev) => ({ ...prev, [preset]: (err as Error).message }));
      }
    } finally {
      setPhase('idle');
      setNotice('');
    }
  };

  const runComparison = async () => {
    if (busy) return;
    setGlobalError('');
    setNotice('');
    setErrors({ buggy: '', fixed: '' });

    try {
      setPhase('buggy');
      const buggyData = await runWithCooldownRetry('buggy', 2);
      setResults((prev) => ({ ...prev, buggy: buggyData }));

      setPhase('cooldown');
      setCooldownLeft(2);
      setNotice('Waiting for runner cooldown before executing FIXED preset…');
      await wait(2200);
      setNotice('');

      setPhase('fixed');
      const fixedData = await runWithCooldownRetry('fixed', 3);
      setResults((prev) => ({ ...prev, fixed: fixedData }));
      setCooldownLeft(2);
    } catch (err) {
      if (err instanceof HttpError && err.status === 429) {
        const waitSec = err.retryAfterSec || 2;
        setCooldownLeft(waitSec);
        setGlobalError(`Runner busy or cooling down (HTTP 429). Retry in ${waitSec}s.`);
      } else {
        setGlobalError((err as Error).message);
      }
    } finally {
      setPhase('idle');
      setNotice('');
    }
  };

  return (
    <div className="dashboard">
      <header className="dash-hero">
        <div>
          <h1>Redeliver Reliability Dashboard</h1>
          <p className="muted">
            Executes real fault-injected payment webhook experiments against isolated <code>buggy</code> and{' '}
            <code>fixed</code> stores{activeSeed !== undefined ? <> (seed <code>{activeSeed}</code>)</> : null}.
          </p>
        </div>
        <div className="health-group">
          <span className={`pill pill-health-${health}`}>
            {health === 'online' ? 'Demo API online' : health === 'offline' ? 'Demo API offline' : 'Checking API…'}
          </span>
          <button type="button" className="btn-quiet btn-sm" onClick={() => void checkHealth()} disabled={busy}>
            Refresh
          </button>
        </div>
      </header>

      <div className="action-bar">
        <button type="button" className="btn-primary" onClick={() => void runComparison()} disabled={busy || cooldownLeft > 0}>
          {busy
            ? phase === 'buggy'
              ? 'Running BUGGY…'
              : phase === 'cooldown'
                ? 'Cooling down…'
                : 'Running FIXED…'
            : cooldownLeft > 0
              ? `Run Comparison (${cooldownLeft}s)`
              : 'Run Comparison'}
        </button>
        <button type="button" className="btn-quiet" onClick={() => void runSingle('buggy')} disabled={busy || cooldownLeft > 0}>
          Run Buggy Only
        </button>
        <button type="button" className="btn-quiet" onClick={() => void runSingle('fixed')} disabled={busy || cooldownLeft > 0}>
          Run Fixed Only
        </button>
      </div>

      {notice && <p className="notice-bar" role="status">{notice}</p>}
      {globalError && <p className="inline-alert" role="alert">{globalError}</p>}

      {results.buggy && results.fixed && (
        <section className="comparison-banner">
          <div>
            <strong>Comparison Result</strong>
            <span className="muted"> · Seed <code>{results.buggy.seed}</code></span>
          </div>
          <p>
            BUGGY: <strong>{results.buggy.passed ? 'PASS' : 'FAIL'}</strong> ({results.buggy.summary.duplicate_shipments}{' '}
            duplicate shipment{results.buggy.summary.duplicate_shipments === 1 ? '' : 's'}) &nbsp;|&nbsp; FIXED:{' '}
            <strong>{results.fixed.passed ? 'PASS' : 'FAIL'}</strong> ({results.fixed.summary.duplicate_shipments}{' '}
            duplicate shipment{results.fixed.summary.duplicate_shipments === 1 ? '' : 's'})
          </p>
        </section>
      )}

      <div className="preset-grid">
        <PresetCard preset="buggy" result={results.buggy} running={phase === 'buggy'} error={errors.buggy} />
        <PresetCard preset="fixed" result={results.fixed} running={phase === 'fixed'} error={errors.fixed} />
      </div>
    </div>
  );
}
