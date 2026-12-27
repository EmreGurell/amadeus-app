type ListenEnv = {
  AMADEUS_BIND_HOST?: string;
  AMADEUS_TASKS_TOKEN?: string;
};

export function resolveListenHost(
  env: ListenEnv,
  accountExists: boolean,
): string {
  const hasToken = Boolean(env.AMADEUS_TASKS_TOKEN);
  const host = env.AMADEUS_BIND_HOST || (hasToken ? '0.0.0.0' : '127.0.0.1');

  // Keep first-run ownership local unless a service credential is configured.
  if (
    !hasToken &&
    !accountExists &&
    !['127.0.0.1', '::1', 'localhost'].includes(host)
  ) {
    throw new Error(
      'Refusing to start on a non-loopback host before account setup. ' +
        'Declare the owner with AMADEUS_OWNER_USERNAME and AMADEUS_OWNER_PASSWORD_HASH (hash: node dist/cli/hash-password), ' +
        'set AMADEUS_TASKS_TOKEN, or set AMADEUS_BIND_HOST to 127.0.0.1, ::1, or localhost.',
    );
  }

  return host;
}
