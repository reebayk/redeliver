export type Preset = 'buggy' | 'fixed';

export type DemoSummary = {
  events_sent: number;
  total_deliveries: number;
  unique_effects: number;
  duplicate_deliveries: number;
  shipment_count: number;
  receipt_count: number;
  duplicate_shipments: number;
  failed_rules: number;
};

export type RuleResult = {
  rule_index: number;
  type: string;
  passed: boolean;
  message: string;
};

export type PlanFault = {
  id: string;
  type: string;
  event_id: string;
  copies?: number;
  concurrent?: boolean;
  concurrent_group?: string;
  delay_ms?: number;
  swap_with?: string;
  attempt?: number;
};

export type TimelineEvent = {
  timestamp: string;
  kind: 'webhook_attempt' | 'effect_delivery' | 'rule_result' | string;
  event_id?: string;
  copy_index?: number;
  concurrent_group?: string;
  attempt?: number;
  status_code?: number;
  duration_ms?: number;
  effect?: string;
  order_id?: string;
  idempotency_key?: string;
  deduplicated?: boolean;
  rule_index?: number;
  rule_type?: string;
  passed?: boolean;
  message?: string;
};

export type DemoRunResponse = {
  preset: Preset;
  seed: number;
  passed: boolean;
  summary: DemoSummary;
  rule_results: RuleResult[];
  state: unknown;
  faults: PlanFault[];
  timeline: TimelineEvent[];
};
