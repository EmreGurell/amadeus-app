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

  const windows = isWindowsPath(normalizedHome);
  const comparablePath = windows ? normalizedPath.toLocaleLowerCase("en-US") : normalizedPath;
  const comparableHome = windows ? normalizedHome.toLocaleLowerCase("en-US") : normalizedHome;
  if (comparablePath === comparableHome) return "~";

  const homePrefix = comparableHome.endsWith("/") ? comparableHome : `${comparableHome}/`;
  return comparablePath.startsWith(homePrefix) ? `~${normalizedPath.slice(normalizedHome.length)}` : normalizedPath;
}

export function isWindowsPath(path: string): boolean {
  return /^[A-Za-z]:[\\/]/.test(path);
}

export function sameFolder(left: string, right: string, homeDir: string): boolean {
  const a = normalizeProjectPath(left, homeDir);
  const b = normalizeProjectPath(right, homeDir);
  return a === b || (isWindowsPath(a) && a.toLocaleLowerCase("en-US") === b.toLocaleLowerCase("en-US"));
}

export function folderName(path: string): string {
  return path.replaceAll("\\", "/").replace(/\/+$/, "").split("/").at(-1) ?? "";
}

const WINDOWS_SYSTEM_FOLDERS = new Set(["windows", "windows.old", "program files", "program files (x86)", "programdata",
  "documents and settings", "recovery", "boot", "perflogs", "system volume information"]);

// Where a bot may work, as the gateway decides it (tools.ClosedInWideRoot, winpath.Ordinary). In the home folder: not
// the folder itself, a hidden one (settings, keys) or the system's app data. On Windows also anywhere on a drive but the
// drive itself, a hidden folder, the system's and the other people's.
export function isWorkableFolder(folder: string, homeDir: string): boolean {
  if (!homeDir) return false;
  const windows = isWindowsPath(homeDir);
  const comparable = (path: string) => {
    const normalized = normalizeProjectPath(path, homeDir);
    return windows ? normalized.toLocaleLowerCase("en-US") : normalized;
  };
  const home = comparable(homeDir);
  const path = comparable(folder);
  if (path.startsWith(`${home}/`)) {
    const top = path.slice(home.length + 1).split("/")[0].toLocaleLowerCase("en-US");
    return !top.startsWith(".") && top !== "library" && top !== "appdata";
  }
  if (!windows || !/^[a-z]:\/./.test(path) || home === path || home.startsWith(`${path}/`)) return false;
  const top = path.slice(3).split("/")[0];
  if (top === "users") return path[0] !== home[0];
  return !/^[.$]/.test(top) && !WINDOWS_SYSTEM_FOLDERS.has(top);
}
