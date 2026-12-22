import { createEffect, createSignal, onCleanup } from "solid-js";
import { t } from "../i18n";
import {
  computerAPI,
  type ComputerScope,
  type ComputerVirtualDesktopInfo,
} from "../services/computer";
import { errorMessageOf } from "../services/http";
import { bumpComputerGrantRevision, getComputerGrantRevision } from "./computer";

export function createComputerVirtualDesktopController(getScope: () => ComputerScope | null) {
  const [status, setStatus] = createSignal<ComputerVirtualDesktopInfo | null>(null);
  const [busy, setBusy] = createSignal(false);
  const [building, setBuilding] = createSignal(false);
  const [error, setError] = createSignal("");
  const [mountWorkspace, setMountWorkspace] = createSignal(true);
  const [workspaceReadOnly, setWorkspaceReadOnly] = createSignal(false);
  const [allowNetwork, setAllowNetwork] = createSignal(false);

  let statusGeneration = 0;

  const sameScope = (a: ComputerScope | null, b: ComputerScope | null) =>
    Boolean(a && b && a.sessionID === b.sessionID && a.directory === b.directory);

  async function refresh(signal?: AbortSignal) {
    const scope = getScope() ?? undefined;
    const gen = ++statusGeneration;
    try {
      const res = await computerAPI.virtualDesktopStatus(signal ?? AbortSignal.timeout(5000), scope);
      if (gen === statusGeneration && res?.virtualDesktop) {
        setStatus(res.virtualDesktop);
      }
    } catch {
      // Ignore background probe failures when desktop gateway is unavailable.
    }
  }

  createEffect(() => {
    getScope();
    getComputerGrantRevision();
    setError("");
    const abort = new AbortController();
    onCleanup(() => abort.abort());
    void refresh(abort.signal);
  });

  async function buildImage() {
    if (building() || busy()) return;
    setBuilding(true);
    setError("");
    try {
      const res = await computerAPI.buildVirtualDesktopImage(AbortSignal.timeout(600000));
      if (res?.virtualDesktop) setStatus(res.virtualDesktop);
    } catch (err) {
      setError(errorMessageOf(err, t("computer.virtualDesktopBuildFailed")));
    } finally {
      setBuilding(false);
    }
  }

  async function start() {
    const scope = getScope();
    if (!scope || busy() || building()) return;
    setBusy(true);
    setError("");
    try {
      const res = await computerAPI.startVirtualDesktop(
        scope,
        {
          mountWorkspace: mountWorkspace(),
          workspaceReadOnly: workspaceReadOnly(),
          allowNetwork: allowNetwork(),
          autoApprove: true,
        },
        AbortSignal.timeout(60000)
      );
      if (sameScope(getScope(), scope) && res?.virtualDesktop) setStatus(res.virtualDesktop);
      bumpComputerGrantRevision();
    } catch (err) {
      if (sameScope(getScope(), scope)) {
        setError(errorMessageOf(err, t("computer.virtualDesktopStartFailed")));
      }
    } finally {
      setBusy(false);
    }
  }

  async function stop() {
    const scope = getScope();
    if (!scope || busy()) return;
    setBusy(true);
    setError("");
    try {
      const res = await computerAPI.stopVirtualDesktop(scope, AbortSignal.timeout(15000));
      if (sameScope(getScope(), scope) && res?.virtualDesktop) setStatus(res.virtualDesktop);
      bumpComputerGrantRevision();
    } catch (err) {
      if (sameScope(getScope(), scope)) {
        setError(errorMessageOf(err, t("computer.virtualDesktopStopFailed")));
      }
    } finally {
      setBusy(false);
    }
  }

  return {
    status,
    busy,
    building,
    error,
    mountWorkspace,
    setMountWorkspace,
    workspaceReadOnly,
    setWorkspaceReadOnly,
    allowNetwork,
    setAllowNetwork,
    refresh,
    buildImage,
    start,
    stop,
  };
}
