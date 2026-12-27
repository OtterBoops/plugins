<script module lang="ts">
  type State = "synced" | "pending" | "exists" | "refused" | "failed" | "duplicate" | "invalid" | "no-ip";
  type DnsRecord = { name: string; container: string; state: State; detail: string; addresses: string[] };
  type Settings = { server: string; zone: string; key: string; algorithm: string; network: string; addresses: string[]; disabled: boolean };
  type Environment = { id: string; name: string };
  type Reply<T> = {
    byEnvironment: { environment: Environment; data: T }[];
    failedEnvironments: { environment: Environment; message: string }[];
  };
  type Status = { settings?: Settings; sync?: { zone: string; problem: string; records: DnsRecord[] } };
  declare const arcane: {
    call<T>(method: "status" | "sync" | "networks" | "save" | "secret", params?: object, options?: { environments: string[] }): Promise<Reply<T>>;
  };
</script>

<script lang="ts">
  import * as Alert from "@getarcaneapp/ui/alert";
  import { ArcaneButton, ButtonTooltip } from "@getarcaneapp/ui/arcane-button";
  import * as ArcaneTooltip from "@getarcaneapp/ui/arcane-tooltip";
  import { Badge, type BadgeVariant } from "@getarcaneapp/ui/badge";
  import { ArrowLeftIcon, ArrowRightIcon, SearchIcon } from "@getarcaneapp/ui/icons";
  import { Input } from "@getarcaneapp/ui/input";
  import * as InputGroup from "@getarcaneapp/ui/input-group";
  import { Label } from "@getarcaneapp/ui/label";
  import * as Select from "@getarcaneapp/ui/select";
  import * as Table from "@getarcaneapp/ui/table";
  import * as Tooltip from "@getarcaneapp/ui/tooltip";
  import { onMount } from "svelte";
  import SettingsIcon from "virtual:icons/solar/settings-bold";

  import "../app.css";

  const pageSize = 20;
  const algorithms = ["hmac-sha256", "hmac-sha384", "hmac-sha512", "hmac-sha224", "hmac-sha1"];
  const list = "divide-y divide-border/50 rounded-lg border border-border/70 *:grid *:items-center *:gap-x-8 *:gap-y-2 *:px-5 *:py-3 md:*:grid-cols-[minmax(0,1fr)_minmax(12rem,22rem)]";
  const states: Record<State, { label: string; badge: BadgeVariant; dot: string }> = {
    synced: { label: "Synced", badge: "green", dot: "bg-success" },
    pending: { label: "Pending", badge: "amber", dot: "bg-warning" },
    exists: { label: "Exists", badge: "blue", dot: "bg-info" },
    refused: { label: "Refused", badge: "red", dot: "bg-destructive" },
    failed: { label: "Failed", badge: "red", dot: "bg-destructive" },
    duplicate: { label: "Duplicate", badge: "red", dot: "bg-destructive" },
    invalid: { label: "Invalid name", badge: "red", dot: "bg-destructive" },
    "no-ip": { label: "No IP", badge: "gray", dot: "bg-muted-foreground" },
  };

  let status = $state.raw<Reply<Status>>();
  let errors = $state.raw<string[]>([]);
  let search = $state("");
  let selected = $state<State>();
  let page = $state(0);
  let busy = $state(false);
  let form = $state<Awaited<ReturnType<typeof readSettings>>>();

  const environments = $derived(status?.byEnvironment ?? []);
  const problems = $derived([...new Set([
    ...errors,
    ...(status?.failedEnvironments ?? []).map(({ environment, message }) => `${environment.name}: ${message}`),
    ...environments.flatMap(({ environment, data }) => data.sync?.problem ? [`${environment.name}: ${data.sync.problem}`] : []),
  ])]);
  const records = $derived(environments.flatMap(({ environment, data }) => (data.sync?.records ?? []).map((item) => {
    const zone = "." + data.sync!.zone;
    const inZone = item.name.endsWith(zone);
    return {
      ...item,
      environment,
      label: inZone ? item.name.slice(0, -zone.length) : trim(item.name),
      zone: inZone ? trim(zone) : "",
    };
  })).sort((a, b) => a.name.localeCompare(b.name)));
  const counts = $derived((Object.keys(states) as State[])
    .map((state) => ({ state, count: records.filter((item) => item.state === state).length }))
    .filter(({ state, count }) => count || state === selected));
  const matches = $derived(records.filter((item) => (!selected || item.state === selected)
    && [item.name, item.container, item.environment.name, ...item.addresses].some((value) => value.toLowerCase().includes(search.trim().toLowerCase()))));
  const current = $derived(Math.max(0, Math.min(page, Math.ceil(matches.length / pageSize) - 1)));
  const configured = $derived(environments.find(({ data }) => data.settings));
  const rows = $derived(matches.slice(current * pageSize, (current + 1) * pageSize));

  function trim(name: string) {
    return name.replace(/\.$/, "");
  }

  function sources(networks: string[]) {
    return [
      { value: "off", label: "Don't sync" },
      { value: "network:", label: "All networks" },
      ...networks.map((network) => ({ value: "network:" + network, label: network })),
      { value: "fixed", label: "Fixed IP" },
    ];
  }

  async function readSettings() {
    const networks = new Map<string, string[]>();
    try {
      for (const { environment, data } of (await arcane.call<{ networks: string[] }>("networks")).byEnvironment) {
        networks.set(environment.id, data.networks);
      }
    } catch (cause) {
      errors = [explain(cause)];
    }
    const shared = configured?.data.settings;
    return {
      server: shared?.server ?? "",
      zone: trim(shared?.zone ?? ""),
      key: trim(shared?.key ?? ""),
      secret: "",
      algorithm: trim(shared?.algorithm ?? "hmac-sha256"),
      environments: environments.map(({ environment, data: { settings } }) => ({
        ...environment,
        known: Boolean(settings),
        networks: [...new Set([...networks.get(environment.id) ?? [], settings?.network ?? ""])].filter(Boolean).sort(),
        // Once one environment is set up, others only join when chosen.
        source: (settings ? settings.disabled : shared) ? "off" : settings?.addresses.length ? "fixed" : "network:" + (settings?.network ?? ""),
        addresses: (settings?.addresses ?? []).join(", "),
      })),
    };
  }

  function explain(cause: unknown) {
    return (cause as Error)?.message || String(cause);
  }

  async function load() {
    try {
      status = await arcane.call<Status>("status");
      if (!form) errors = [];
    } catch (cause) {
      errors = [explain(cause)];
    }
  }

  async function sync() {
    busy = true;
    let failures: string[];
    try {
      const { failedEnvironments } = await arcane.call<unknown>("sync");
      failures = failedEnvironments.map(({ environment, message }) => `${environment.name}: ${message}`);
    } catch (cause) {
      failures = [explain(cause)];
    }
    await load();
    errors = [...errors, ...failures];
    busy = false;
  }

  async function save(event: SubmitEvent) {
    event.preventDefault();
    if (!form) return;
    busy = true;
    const { server, zone, key, algorithm } = form;
    const targets = form.environments.filter((item) => item.known || item.source !== "off");
    let secret = form.secret.trim();
    const failures = await Promise.all(targets.map(async (item) => {
      try {
        if (!secret && !item.known && configured) {
          const reply = await arcane.call<{ secret: string }>("secret", {}, { environments: [configured.environment.id] });
          secret = reply.byEnvironment[0]?.data.secret ?? "";
        }
        await arcane.call("save", {
          server: server.trim(),
          zone: zone.trim(),
          key: key.trim(),
          secret,
          algorithm,
          network: item.source.startsWith("network:") ? item.source.slice("network:".length) : "",
          addresses: item.source === "fixed" ? item.addresses.split(/[\s,]+/).filter(Boolean) : [],
          disabled: item.source === "off",
        }, { environments: [item.id] });
        return "";
      } catch (cause) {
        return `${item.name}: ${explain(cause)}`;
      }
    }));
    errors = failures.filter(Boolean);
    busy = false;
    if (errors.length) return;
    form = undefined;
    await sync();
  }

  onMount(() => {
    void load().then(async () => {
      if (environments.length && !environments.some(({ data }) => data.settings || data.sync)) form = await readSettings();
    });
    const timer = setInterval(load, 30_000);
    return () => clearInterval(timer);
  });
</script>

{#snippet badge(state: State)}
  <Badge variant={states[state].badge} size="sm">{states[state].label}</Badge>
{/snippet}

<Tooltip.Provider>
  <ButtonTooltip />
  <main class="flex flex-col">
    {#if problems.length}
      <div class="flex flex-col gap-2 px-4 pt-4">
        {#each problems as problem (problem)}
          <Alert.Root variant="destructive-subtle" size="sm">
            <Alert.Description class="wrap-anywhere">{problem}</Alert.Description>
          </Alert.Root>
        {/each}
      </div>
    {/if}

    {#if form}
      <form class="mx-auto flex w-full max-w-4xl flex-col gap-3 p-5" onsubmit={save}>
        <div class={list}>
          <div>
            <Label for="server" weight="semibold">DNS server</Label>
            <Input id="server" required placeholder="192.168.1.2" bind:value={form.server} />
          </div>
          <div>
            <Label for="zone" weight="semibold">Zone</Label>
            <Input id="zone" required placeholder="home.example.com" bind:value={form.zone} />
          </div>
          <div>
            <Label for="key" weight="semibold">Key name</Label>
            <Input id="key" required bind:value={form.key} />
          </div>
          <div>
            <Label for="secret" weight="semibold">Secret</Label>
            <Input id="secret" type="password" autocomplete="off" required={!configured} placeholder={configured ? "Unchanged" : ""} bind:value={form.secret} />
          </div>
          <div>
            <Label for="algorithm" weight="semibold">Algorithm</Label>
            <Select.Root type="single" bind:value={form.algorithm}>
              <Select.Trigger id="algorithm" class="w-full"><span>{form.algorithm}</span></Select.Trigger>
              <Select.Content>
                {#each algorithms as algorithm (algorithm)}<Select.Item value={algorithm} />{/each}
              </Select.Content>
            </Select.Root>
          </div>
        </div>
        <h2 class="mt-3 text-base font-semibold">Environments</h2>
        <div class={list}>
          {#each form.environments as item (item.id)}
            {const options = $derived(sources(item.networks))}
            <div>
              <Label for="source-{item.id}" weight="semibold">{item.name}</Label>
              <div class="flex flex-col gap-2">
                <Select.Root type="single" bind:value={item.source}>
                  <Select.Trigger id="source-{item.id}" class="w-full" aria-label="Sync {item.name}">
                    <span>{options.find(({ value }) => value === item.source)?.label}</span>
                  </Select.Trigger>
                  <Select.Content>
                    {#each options as option (option.value)}<Select.Item value={option.value} label={option.label} />{/each}
                  </Select.Content>
                </Select.Root>
                {#if item.source === "fixed"}
                  <Input aria-label="Fixed IP for {item.name}" required placeholder="192.168.1.10" bind:value={item.addresses} />
                {/if}
              </div>
            </div>
          {/each}
        </div>
        <footer class="flex justify-end gap-2">
          <ArcaneButton action="cancel" onclick={() => { form = undefined; errors = []; }} />
          <ArcaneButton action="save" type="submit" loading={busy} />
        </footer>
      </form>
    {:else if status}
      <div class="flex flex-wrap items-center gap-x-3 gap-y-2 px-4 py-3">
        <InputGroup.Root class="md:w-64">
          <InputGroup.Addon><SearchIcon /></InputGroup.Addon>
          <InputGroup.Input type="search" aria-label="Search" placeholder="Search…" bind:value={search} oninput={() => (page = 0)} />
        </InputGroup.Root>
        <div class="flex flex-wrap gap-1">
          {#each counts as { state, count } (state)}
            <ArcaneButton
              action="base"
              size="sm"
              tone={selected === state ? "outline-primary" : "ghost"}
              aria-pressed={selected === state}
              onclick={() => { selected = selected === state ? undefined : state; page = 0; }}
            >
              <span class={["size-2 rounded-full", states[state].dot]}></span>
              <strong class="font-semibold tabular-nums">{count}</strong>
              <span class="text-xs text-muted-foreground">{states[state].label}</span>
            </ArcaneButton>
          {/each}
        </div>
        <nav class="ml-auto flex items-center gap-1 text-muted-foreground" aria-label="Pagination">
          {#if matches.length}
            <span class="px-1 whitespace-nowrap tabular-nums">{current * pageSize + 1}–{current * pageSize + rows.length} of {matches.length}</span>
          {/if}
          {#if matches.length > pageSize}
            <ArcaneButton action="base" tone="ghost" size="icon" icon={ArrowLeftIcon} aria-label="Previous page" disabled={!current} onclick={() => (page = current - 1)} />
            <ArcaneButton action="base" tone="ghost" size="icon" icon={ArrowRightIcon} aria-label="Next page" disabled={(current + 1) * pageSize >= matches.length} onclick={() => (page = current + 1)} />
          {/if}
          <ArcaneButton action="sync" tone="outline-primary" customLabel="Sync now" loading={busy} onclick={sync} />
          <ArcaneButton action="base" size="icon" icon={SettingsIcon} aria-label="Settings" onclick={async () => (form = await readSettings())} />
        </nav>
      </div>
      <div class="overflow-x-auto px-2 pb-2">
        <Table.Root>
          <Table.Header>
            <Table.Row>
              <Table.Head>Name</Table.Head>
              <Table.Head class="max-md:rounded-r-lg">Status</Table.Head>
              {#if environments.length > 1}<Table.Head class="max-md:hidden">Environment</Table.Head>{/if}
              <Table.Head class="max-md:hidden">IP address</Table.Head>
            </Table.Row>
          </Table.Header>
          <Table.Body>
            {#each rows as item (`${item.environment.id}/${item.container}/${item.name}`)}
              <Table.Row variant="static">
                <Table.Cell class="font-medium max-md:whitespace-normal max-md:wrap-anywhere" title={item.container}>
                  {item.label}<span class="font-normal text-muted-foreground">{item.zone}</span>
                </Table.Cell>
                <Table.Cell>
                  {#if item.detail}
                    <ArcaneTooltip.Root>
                      <ArcaneTooltip.Trigger>{@render badge(item.state)}</ArcaneTooltip.Trigger>
                      <ArcaneTooltip.Content>{item.detail}</ArcaneTooltip.Content>
                    </ArcaneTooltip.Root>
                  {:else}
                    {@render badge(item.state)}
                  {/if}
                </Table.Cell>
                {#if environments.length > 1}<Table.Cell class="text-muted-foreground max-md:hidden">{item.environment.name}</Table.Cell>{/if}
                <Table.Cell class="font-mono max-md:hidden">{item.addresses.join(", ") || "—"}</Table.Cell>
              </Table.Row>
            {:else}
              <Table.Row variant="static">
                <Table.Cell colspan={4} class="h-32 text-center text-muted-foreground">No records</Table.Cell>
              </Table.Row>
            {/each}
          </Table.Body>
        </Table.Root>
      </div>
    {/if}
  </main>
</Tooltip.Provider>
