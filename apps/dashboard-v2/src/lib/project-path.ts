function normalizeSeparators(path: string): string {
  const slashPath = path.replace(/\\/g, "/");
  const uncPrefix = slashPath.startsWith("//") ? "//" : "";
  const remainder = uncPrefix ? slashPath.slice(2) : slashPath;
  return uncPrefix + remainder.replace(/\/{2,}/g, "/");
}

function stripTrailingSeparators(path: string): string {
  const stripped = path.replace(/\/+$/, "");
  return stripped || (path.startsWith("/") ? "/" : "");
}

export function normalizeProjectPath(path: string, homeDir: string): string {
  let normalized = normalizeSeparators(path);
  const normalizedHome = stripTrailingSeparators(normalizeSeparators(homeDir));

  if (normalized === "~" && normalizedHome) {
    normalized = normalizedHome;
  } else if (normalized.startsWith("~/") && normalizedHome) {
    const homePrefix = normalizedHome.endsWith("/") ? normalizedHome : `${normalizedHome}/`;
    normalized = `${homePrefix}${normalized.slice(2)}`;
  }

  return stripTrailingSeparators(normalizeSeparators(normalized));
}

export function abbreviateHomePath(path: string, homeDir: string): string {
  const normalizedPath = normalizeProjectPath(path, homeDir);
  const normalizedHome = normalizeProjectPath(homeDir, homeDir);
  if (!normalizedPath || !normalizedHome) return normalizedPath;

  const isWindowsPath = /^[A-Za-z]:\//.test(normalizedHome);
  const comparablePath = isWindowsPath ? normalizedPath.toLocaleLowerCase("en-US") : normalizedPath;
  const comparableHome = isWindowsPath ? normalizedHome.toLocaleLowerCase("en-US") : normalizedHome;
  if (comparablePath === comparableHome) return "~";

  const homePrefix = comparableHome.endsWith("/") ? comparableHome : `${comparableHome}/`;
  return comparablePath.startsWith(homePrefix) ? `~${normalizedPath.slice(normalizedHome.length)}` : normalizedPath;
}
