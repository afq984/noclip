interface UpdateEnvironment {
  workers?: ServiceWorkerContainer;
  storage: Pick<Storage, "getItem" | "setItem">;
  reload: () => void;
}
export async function updateShell(shell: string, env: UpdateEnvironment = {
  workers: navigator.serviceWorker, storage: sessionStorage, reload: () => location.reload(),
}): Promise<void> {
  const key = `hub.shell-reload:${shell}`;
  if (env.storage.getItem(key)) throw Error("The app and hub are still incompatible after reloading.");
  const registration = await env.workers?.getRegistration();
  if (registration) await newestShell(registration);
  env.storage.setItem(key, "1");
  env.reload();
}
/** Asks the hub for a newer shell, and waits until it's the one that a reload gets. Fails if the
 * hub doesn't answer. */
export async function newestShell(registration: ServiceWorkerRegistration): Promise<void> {
  await registration.update();
  const worker = registration.installing ?? registration.waiting ?? registration.active;
  if (worker && worker.state !== "activated") await new Promise<void>((resolve, reject) => {
    const cleanup = () => { clearTimeout(timer); worker.removeEventListener("statechange", changed); };
    const changed = () => {
      if (worker.state === "activated") { cleanup(); resolve(); }
      if (worker.state === "redundant") { cleanup(); reject(Error("Shell worker installation failed")); }
    };
    const timer = setTimeout(() => { cleanup(); reject(Error("Shell worker activation timed out")); }, 15_000);
    worker.addEventListener("statechange", changed);
    changed();
  });
}
