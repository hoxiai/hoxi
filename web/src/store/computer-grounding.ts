import { createEffect, createMemo, createSignal, onCleanup } from "solid-js";
import { t } from "../i18n";
import { computerAPI, type ComputerGroundingConfig } from "../services/computer";
import { errorMessageOf } from "../services/http";
import { getInternalLLMProviderModelGroups } from "./provider-catalog";

export interface GroundingModelChoice {
  key: string;
  providerID: string;
  providerName: string;
  modelID: string;
  modelName: string;
}

export function createComputerGroundingController() {
  const [config, setConfig] = createSignal<ComputerGroundingConfig>({ enabled: false, refine: true });
  const [loaded, setLoaded] = createSignal(false);
  const [saving, setSaving] = createSignal(false);
  const [error, setError] = createSignal("");
  let revision = 0;

  const modelChoices = createMemo<GroundingModelChoice[]>(() => {
    const groups = getInternalLLMProviderModelGroups();
    const out: GroundingModelChoice[] = [];
    for (const g of groups) {
      for (const m of g.models) {
        out.push({
          key: `${g.providerID}::${m.id}`,
          providerID: g.providerID,
          providerName: g.providerName || g.providerID,
          modelID: m.id,
          modelName: m.name || m.id,
        });
      }
    }
    return out;
  });

  const selectedKey = createMemo(() => {
    const c = config();
    return c.providerID && c.modelID ? `${c.providerID}::${c.modelID}` : "";
  });

  createEffect(() => {
    const abort = new AbortController();
    const loadRev = ++revision;
    onCleanup(() => abort.abort());
    void computerAPI
      .grounding(abort.signal)
      .then((res) => {
        if (!abort.signal.aborted && loadRev === revision && res?.grounding) {
          setConfig(res.grounding);
        }
        if (!abort.signal.aborted) setLoaded(true);
      })
      .catch(() => {
        if (!abort.signal.aborted) setLoaded(true);
      });
  });

  async function save(next: ComputerGroundingConfig): Promise<boolean> {
    const saveRev = ++revision;
    setSaving(true);
    setError("");
    try {
      const res = await computerAPI.setGrounding(next, AbortSignal.timeout(5000));
      if (saveRev === revision) {
        setConfig(res.grounding);
      }
      return true;
    } catch (err) {
      if (saveRev === revision) {
        setError(errorMessageOf(err, t("computer.settingsUnavailable")));
      }
      return false;
    } finally {
      if (saveRev === revision) {
        setSaving(false);
      }
    }
  }

  function setEnabled(enabled: boolean): Promise<boolean> {
    const cur = config();
    let providerID = cur.providerID ?? "";
    let modelID = cur.modelID ?? "";
    if (enabled && (!providerID || !modelID)) {
      const first = modelChoices()[0];
      if (!first) return Promise.resolve(false);
      providerID = first.providerID;
      modelID = first.modelID;
    }
    return save({ ...cur, enabled, providerID, modelID });
  }

  function selectModel(key: string): Promise<boolean> {
    const cur = config();
    if (!key) {
      return save({ ...cur, enabled: false, providerID: "", modelID: "", baseURL: "", npm: "" });
    }
    const idx = key.indexOf("::");
    if (idx <= 0) return Promise.resolve(false);
    const providerID = key.slice(0, idx);
    const modelID = key.slice(idx + 2);
    const sameProvider = providerID === (cur.providerID ?? "");
    return save({
      ...cur,
      enabled: true,
      providerID,
      modelID,
      baseURL: sameProvider ? cur.baseURL : "",
      npm: sameProvider ? cur.npm : "",
    });
  }

  function setRefine(refine: boolean): Promise<boolean> {
    return save({ ...config(), refine });
  }

  return {
    config,
    loaded,
    saving,
    error,
    modelChoices,
    selectedKey,
    setEnabled,
    selectModel,
    setRefine,
  };
}
