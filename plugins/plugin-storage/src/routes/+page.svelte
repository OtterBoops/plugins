<script module lang="ts">
  type Usage = { id: string; native: number; other: number; assets: number };
  type Scan = { target: string; packages: Usage[] };
  type Agent = { id: string; name: string };
  type Scans = {
    byEnvironment: { environment: Agent; data: Scan }[];
    failedEnvironments: { environment: Agent; message: string }[];
  };
  declare const arcane: {
    context: { target: string };
    call(method: "scan"): Promise<Scans>;
  };
</script>

<script lang="ts">
  import * as Alert from "@getarcaneapp/ui/alert";
  import { ArcaneButton } from "@getarcaneapp/ui/arcane-button";
  import { Badge } from "@getarcaneapp/ui/badge";
  import * as Empty from "@getarcaneapp/ui/empty";
  import { Input } from "@getarcaneapp/ui/input";
  import * as Table from "@getarcaneapp/ui/table";
  import * as Tooltip from "@getarcaneapp/ui/tooltip";
  import { onMount } from "svelte";

  import "../app.css";

  let compact = $state(true);
  const categories = [
    { key: "native", name: "Current platform", color: "bg-primary" },
    { key: "other", name: "Other platforms", color: "bg-info" },
    { key: "assets", name: "Assets & metadata", color: "bg-success" },
  ] as const;

  let scans = $state<Scans>();
  let loading = $state(false);
  let error = $state("");
  let filter = $state("");
  const agents = $derived((scans?.byEnvironment ?? []).map(({ environment, data }) => ({
    ...environment, target: data.target, count: data.packages.length,
    bytes: data.packages.reduce((sum, item) => sum + size(item), 0),
  })).sort((a, b) => b.bytes - a.bytes));
  const packages = $derived.by(() => {
    const totals = new Map<string, Usage>();
    for (const item of (scans?.byEnvironment ?? []).flatMap(({ data }) => data.packages)) {
      const prior = totals.get(item.id) ?? { id: item.id, native: 0, other: 0, assets: 0 };
      totals.set(item.id, {
        id: item.id,
        native: prior.native + item.native,
        other: prior.other + item.other,
        assets: prior.assets + item.assets,
      });
    }
    return [...totals.values()];
  });
  const breakdown = $derived(categories.map((part) => ({
    ...part, bytes: packages.reduce((sum, item) => sum + item[part.key], 0),
  })));
  const total = $derived(breakdown.reduce((sum, part) => sum + part.bytes, 0));
  const rows = $derived(packages.filter((item) => item.id.includes(filter.trim().toLowerCase()))
    .sort((a, b) => size(b) - size(a)));

  function size(item: Usage) {
    return item.native + item.other + item.assets;
  }

  function format(bytes: number) {
    const units = ["B", "KiB", "MiB", "GiB", "TiB"];
    let unit = 0;
    while (bytes >= 1024 && unit < units.length - 1) {
      bytes /= 1024;
      unit++;
    }
    return bytes.toFixed(unit ? 1 : 0) + " " + units[unit];
  }

  async function refresh() {
    loading = true;
    error = "";
    try {
      scans = await arcane.call("scan");
    } catch (cause) {
      error = (cause as Error)?.message || String(cause);
    } finally {
      loading = false;
    }
  }

  onMount(() => {
    compact = arcane.context.target === "dashboard.widget";
    void refresh();
  });
</script>

<Tooltip.Provider>
  <main class={["flex flex-col gap-5", !compact && "p-5"]}>
    <header class="flex items-center justify-between gap-2">
      <div class="flex flex-wrap items-center gap-x-3 gap-y-1.5 text-muted-foreground" aria-live="polite">
        {#if scans}
          <strong class="text-2xl font-semibold text-card-foreground tabular-nums">{format(total)}</strong>
          <span>{packages.length} {packages.length === 1 ? "plugin" : "plugins"}</span>
          <span>{agents.length} {agents.length === 1 ? "agent" : "agents"}</span>
        {:else}
          <span>{loading ? "Scanning plugin files…" : "Plugin files"}</span>
        {/if}
      </div>
      <ArcaneButton action="refresh" size="sm" customLabel="Rescan" loadingLabel="Scanning…" {loading} onclick={refresh} />
    </header>

    {#if error}
      <Alert.Root variant="destructive-subtle" size="sm">
        <Alert.Description class="wrap-anywhere">Could not scan plugin files. {error}</Alert.Description>
      </Alert.Root>
    {/if}
    {#each scans?.failedEnvironments ?? [] as failure (failure.environment.id)}
      <Alert.Root variant="destructive-subtle" size="sm">
        <Alert.Description class="wrap-anywhere">{failure.environment.name}: {failure.message}</Alert.Description>
      </Alert.Root>
    {/each}

    {#if scans && packages.length}
      <div class="flex h-2 gap-0.5" aria-hidden="true">
        {#each breakdown as part (part.key)}
          {#if part.bytes}
            <span class={["min-w-1 rounded-full", part.color]} style:flex-grow={part.bytes}></span>
          {/if}
        {/each}
      </div>
      <dl class="grid gap-2 md:grid-cols-3 md:gap-4">
        {#each breakdown as part (part.key)}
          <div class="flex flex-wrap items-center justify-between gap-x-3 gap-y-0.5 md:justify-start">
            <dt class="flex items-center gap-2 text-muted-foreground">
              <span class={["size-2 rounded-full", part.color]}></span>{part.name}
            </dt>
            <dd class="font-medium tabular-nums">{format(part.bytes)}</dd>
          </div>
        {/each}
      </dl>

      <section class="flex flex-col gap-3">
        <h2 class="text-base font-semibold">Agents</h2>
        <Table.Root>
          <Table.Header>
            <Table.Row>
              <Table.Head>Agent</Table.Head>
              <Table.Head class="max-md:hidden">Platform</Table.Head>
              <Table.Head class="text-right max-md:hidden">Plugins</Table.Head>
              <Table.Head class="text-right">Total</Table.Head>
            </Table.Row>
          </Table.Header>
          <Table.Body>
            {#each agents as agent (agent.id)}
              <Table.Row variant="static">
                <Table.Cell class="font-medium whitespace-normal wrap-anywhere">{agent.name}</Table.Cell>
                <Table.Cell class="max-md:hidden"><Badge variant="gray" size="sm" class="font-mono">{agent.target}</Badge></Table.Cell>
                <Table.Cell class="text-right text-muted-foreground max-md:hidden">{agent.count}</Table.Cell>
                <Table.Cell class="text-right font-medium">{format(agent.bytes)}</Table.Cell>
              </Table.Row>
            {/each}
          </Table.Body>
        </Table.Root>
      </section>

      {#if !compact}
        <section class="flex flex-col gap-3">
          <div class="flex flex-wrap items-center justify-between gap-x-3 gap-y-1.5">
            <h2 class="text-base font-semibold">Installed plugins</h2>
            <Input type="search" class="w-64 max-w-full" aria-label="Filter plugins" placeholder="Filter plugins…" bind:value={filter} />
          </div>
          <Table.Root>
            <Table.Header>
              <Table.Row>
                <Table.Head>Plugin</Table.Head>
                {#each categories as part (part.key)}<Table.Head class="text-right max-md:hidden">{part.name}</Table.Head>{/each}
                <Table.Head class="text-right">Total</Table.Head>
              </Table.Row>
            </Table.Header>
            <Table.Body>
              {#each rows as item (item.id)}
                <Table.Row variant="static">
                  <Table.Cell class="font-medium whitespace-normal wrap-anywhere">{item.id}</Table.Cell>
                  {#each categories as part (part.key)}
                    <Table.Cell class="text-right text-muted-foreground max-md:hidden">{format(item[part.key])}</Table.Cell>
                  {/each}
                  <Table.Cell class="text-right font-medium">{format(size(item))}</Table.Cell>
                </Table.Row>
              {:else}
                <Table.Row variant="static">
                  <Table.Cell colspan={5} class="h-24 text-center text-muted-foreground">No matching plugins</Table.Cell>
                </Table.Row>
              {/each}
            </Table.Body>
          </Table.Root>
        </section>
      {/if}
    {:else if scans}
      <Empty.Root>
        <Empty.Description>No plugin files found.</Empty.Description>
      </Empty.Root>
    {/if}
  </main>
</Tooltip.Provider>
