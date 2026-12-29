/** Runs check for every row of a table in one test, naming the row that fails. */
export async function cases<T>(rows: readonly T[], check: (row: T) => void | Promise<void>) {
  for (const row of rows) {
    try {
      await check(row);
    } catch (e) {
      if (e instanceof Error) e.message = `${JSON.stringify(row)}: ${e.message}`;
      throw e;
    }
  }
}

/** cases for rows that are the check's argument list. */
export function casesOf<T extends unknown[] | [unknown]>(rows: readonly T[], check: (...row: T) => void | Promise<void>): Promise<void>;
export function casesOf<T extends readonly unknown[]>(rows: readonly T[], check: (...row: [...T]) => void | Promise<void>): Promise<void>;
export function casesOf(rows: readonly (readonly unknown[])[], check: (...row: unknown[]) => void | Promise<void>) {
  return cases(rows, (row) => check(...row));
}
