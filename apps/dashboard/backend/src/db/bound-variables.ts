// SQLite refuses a statement that binds more than SQLITE_MAX_VARIABLE_NUMBER
// values ("too many SQL variables": 32,766 in the bundled build, 999 in older
// ones). A statement whose size follows its input must stay under this budget.
export const MAX_BOUND_VARIABLES = 900;

// Splits items, in order, into groups one statement can bind. variablesPerItem is
// what one item binds (a row's columns, 1 for an IN list); fixedVariables is what
// the statement binds besides the items. An empty list gives no groups. The caller
// runs every group in one transaction, or a failure leaves a partial write.
export function chunkForBinding<T>(
  items: readonly T[],
  variablesPerItem: number,
  fixedVariables = 0,
): T[][] {
  const size = Math.max(
    1,
    Math.floor((MAX_BOUND_VARIABLES - fixedVariables) / variablesPerItem),
  );
  const chunks: T[][] = [];
  for (let start = 0; start < items.length; start += size) {
    chunks.push(items.slice(start, start + size));
  }
  return chunks;
}
