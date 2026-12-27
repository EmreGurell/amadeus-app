// Keep this set aligned with the model cases in internal/router/target_args.go's applyTargetArgs.
export const MODEL_TARGET_BRANDS: ReadonlySet<string> = new Set([
  'claude',
  'codex',
  'antigravity',
  'ollama',
]);

export function supportsModelTargetBrand(brand: string): boolean {
  return MODEL_TARGET_BRANDS.has(brand);
}

export const MODEL_EFFORTS_BY_BRAND: Readonly<Record<string, ReadonlySet<string>>> = {
  claude: new Set(['low', 'medium', 'high', 'xhigh', 'max']),
  codex: new Set(['low', 'minimal', 'medium', 'high', 'xhigh', 'max', 'ultra']),
  antigravity: new Set(['minimal', 'low', 'medium', 'high', 'xhigh', 'max']),
};

// The shape the gateway lets an effort level have (modelcaps.EffortName):
// 1-32 ASCII letters, digits, '-' or '_'.
const EFFORT_SHAPE = /^[A-Za-z0-9_-]{1,32}$/;

export function isEffortShaped(effort: string): boolean {
  return EFFORT_SHAPE.test(effort);
}

export function supportsModelEffort(brand: string, effort: string): boolean {
  return MODEL_EFFORTS_BY_BRAND[brand]?.has(effort) ?? false;
}
