<script module lang="ts">
  type State = "synced" | "pending" | "exists" | "refused" | "failed" | "duplicate" | "invalid" | "no-ip" | "no-zone";
  type DnsRecord = { name: string; target: string; container: string; state: State; detail: string; addresses: string[] };
  type Settings = { server: string; zone: string; key: string; algorithm: string; network: string; addresses: string[]; disabled: boolean; reverse: boolean };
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
  import { ArrowLeftIcon, ArrowRightIcon, SearchIcon } from "@getarcaneapp/ui/icons";
  import { Input } from "@getarcaneapp/ui/input";
  import * as InputGroup from "@getarcaneapp/ui/input-group";
  import { Label } from "@getarcaneapp/ui/label";
  import * as Select from "@getarcaneapp/ui/select";
  import { Switch } from "@getarcaneapp/ui/switch";
  import * as Table from "@getarcaneapp/ui/table";
  import * as Tooltip from "@getarcaneapp/ui/tooltip";
  import { onMount } from "svelte";
  import SettingsIcon from "virtual:icons/solar/settings-bold";

  import "../app.css";

  const pageSize = 20;
  const algorithms = ["hmac-sha256", "hmac-sha384", "hmac-sha512", "hmac-sha224", "hmac-sha1"];
  // Same sizes as the settings pages of Arcane.
  const section = "divide-y divide-border/50 overflow-hidden rounded-xl border border-border/70 bg-card/10 *:px-5 *:py-4";
  const row = "grid gap-x-8 gap-y-2 md:grid-cols-[minmax(0,1fr)_min(22rem,55%)] md:items-center";
  const states: Record<State, { label: string; dot: string }> = {
    synced: { label: "Synced", dot: "bg-success" },
    pending: { label: "Pending", dot: "bg-warning" },
    exists: { label: "Exists", dot: "bg-info" },
    refused: { label: "Refused", dot: "bg-destructive" },
    failed: { label: "Failed", dot: "bg-destructive" },
    duplicate: { label: "Duplicate", dot: "bg-destructive" },
    invalid: { label: "Invalid name", dot: "bg-destructive" },
    "no-ip": { label: "No IP", dot: "bg-muted-foreground" },
    "no-zone": { label: "No reverse zone", dot: "bg-muted-foreground" },
  };

  let status = $state.raw<Reply<Status>>();
  let errors = $state.raw<string[]>([]);
  let search = $state("");
  let selected = $state<State>();
  let page = $state(0);
  let busy = $state(false);
  let form = $state<Awaited<ReturnType<typeof readSettings>>>();
  let opened = $state("");

  const environments = $derived(status?.byEnvironment ?? []);
  const problems = $derived([...new Set([
    ...errors,
    ...(status?.failedEnvironments ?? []).map(({ environment, message }) => `${environment.name}: ${message}`),
    ...environments.flatMap(({ environment, data }) => data.sync?.problem ? [`${environment.name}: ${data.sync.problem}`] : []),
  ])]);
  // PTR records show up next to the name they point to. One without a target could not be removed and gets its own row.
  const records = $derived(environments.flatMap(({ environment, data }) => (data.sync?.records ?? []).filter(({ target }) => !target).map((item) => {
    const zone = "." + data.sync!.zone;
    const inZone = item.name.endsWith(zone);
    return {
      ...item,
      environment,
      label: inZone ? item.name.slice(0, -zone.length) : trim(item.name),
      zone: inZone ? trim(zone) : "",
      pointers: data.sync!.records.filter(({ target }) => target === item.name),
    };
  })).sort((a, b) => a.name.localeCompare(b.name)));
  const counts = $derived((Object.keys(states) as State[])
    .map((state) => ({ state, count: records.filter((item) => item.state === state).length }))
    .filter(({ state, count }) => count || state === selected));
  const matches = $derived(records.filter((item) => (!selected || item.state === selected)
    && [item.name, item.container, item.environment.name, ...item.addresses].some((value) => value.toLowerCase().includes(search.trim().toLowerCase()))));
  const current = $derived(Math.max(0, Math.min(page, Math.ceil(matches.length / pageSize) - 1)));
  const reverse = $derived(environments.some(({ data }) => data.settings?.reverse));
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
      reverse: shared?.reverse ?? false,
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

  async function configure() {
    form = await readSettings();
    opened = JSON.stringify(form);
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
    const { server, zone, key, algorithm, reverse } = form;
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
          reverse,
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
    // Arcane draws a card around every plugin page.
    Object.assign((window.frameElement as HTMLElement).style, {
      outline: "none",
      background: "none",
      borderRadius: "0",
      // Makes room for focus rings and keeps the content in line with the page title.
      marginInline: "-0.25rem",
      width: "calc(100% + 0.5rem)",
    });
    void load().then(async () => {
      if (environments.length && !environments.some(({ data }) => data.settings || data.sync)) await configure();
    });
    const timer = setInterval(load, 30_000);
    return () => clearInterval(timer);
  });
</script>

{#snippet label(id: string, text: string, description: string)}
  <div class="min-w-0">
    <Label for={id} weight="semibold" leading="snug">{text}</Label>
    {#if description}<p id="{id}-help" class="mt-0.5 max-w-[65ch] text-xs-plus leading-5 text-muted-foreground">{description}</p>{/if}
  </div>
{/snippet}

{#snippet mark(state: State)}
  <span class="inline-flex h-5 items-center gap-2 align-bottom">
    <span class={["size-1.5 rounded-full", states[state].dot]}></span>{states[state].label}
  </span>
{/snippet}

{#snippet result(state: State, detail: string)}
  {#if detail}
    <ArcaneTooltip.Root>
      <ArcaneTooltip.Trigger class="align-bottom">{@render mark(state)}</ArcaneTooltip.Trigger>
      <ArcaneTooltip.Content>{detail}</ArcaneTooltip.Content>
    </ArcaneTooltip.Root>
  {:else}
    {@render mark(state)}
  {/if}
{/snippet}

<Tooltip.Provider>
  <ButtonTooltip />
  <main class="flex flex-col gap-4 p-1">
    {#each problems as problem (problem)}
      <Alert.Root variant="destructive-subtle" size="sm" class="rounded-none border-0 bg-transparent p-0">
        <Alert.Description class="wrap-anywhere text-destructive!">{problem}</Alert.Description>
      </Alert.Root>
    {/each}

    {#if form}
      <form class="flex flex-col gap-6" onsubmit={save}>
        <div class="flex flex-wrap items-center justify-end gap-2">
          {#if JSON.stringify(form) !== opened}<span class="mr-2 text-xs text-warning-foreground">Unsaved changes</span>{/if}
          <ArcaneButton action="cancel" onclick={() => { form = undefined; errors = []; }} />
          <ArcaneButton action="save" type="submit" loading={busy} />
        </div>

        <section class="flex flex-col gap-3">
          <div>
            <h2 class="text-base font-semibold">DNS server</h2>
            <p class="text-xs-plus leading-5 text-muted-foreground">The server and TSIG key that publish your containers. All environments share them.</p>
          </div>
          <div class={section}>
            <div class={row}>
              {@render label("server", "Server", "Must accept RFC 2136 updates over TCP. Uses port 53 unless you add one.")}
              <Input id="server" aria-describedby="server-help" required placeholder="192.168.1.2" bind:value={form.server} />
            </div>
            <div class={row}>
              {@render label("zone", "Zone", "Each running container gets a name in this zone.")}
              <Input id="zone" aria-describedby="zone-help" required placeholder="home.example.com" bind:value={form.zone} />
            </div>
            <div class={row}>
              {@render label("key", "Key name", "The key must be allowed to update A, AAAA and DHCID records.")}
              <Input id="key" aria-describedby="key-help" required bind:value={form.key} />
            </div>
            <div class={row}>
              {@render label("secret", "Secret", "")}
              <Input id="secret" type="password" autocomplete="off" required={!configured} placeholder={configured ? "Unchanged" : ""} bind:value={form.secret} />
            </div>
            <div class={row}>
              {@render label("algorithm", "Algorithm", "")}
              <Select.Root type="single" bind:value={form.algorithm}>
                <Select.Trigger id="algorithm" class="w-full"><span>{form.algorithm}</span></Select.Trigger>
                <Select.Content>
                  {#each algorithms as algorithm (algorithm)}<Select.Item value={algorithm} />{/each}
                </Select.Content>
              </Select.Root>
            </div>
            <div class="flex items-center justify-between gap-8">
              {@render label("reverse", "Reverse DNS", "Also publishes a PTR record for each address. The key must be allowed to update PTR and DHCID records in your reverse zones. Addresses shared by several containers are skipped.")}
              <Switch id="reverse" aria-describedby="reverse-help" bind:checked={form.reverse} />
            </div>
          </div>
        </section>

        <section class="flex flex-col gap-3">
          <div>
            <h2 class="text-base font-semibold">Environments</h2>
            <p class="text-xs-plus leading-5 text-muted-foreground">Which container addresses each environment publishes.</p>
          </div>
          <div class={section}>
            {#each form.environments as item (item.id)}
              {const options = $derived(sources(item.networks))}
              <div class={row}>
                {@render label(`source-${item.id}`, item.name, "")}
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
        </section>
      </form>
    {:else if status}
      <div class="flex flex-wrap items-center gap-x-4 gap-y-2">
        <InputGroup.Root class="rounded-none border-0 bg-transparent shadow-none has-[[data-slot=input-group-control]:focus-visible]:bg-transparent has-[[data-slot=input-group-control]:focus-visible]:shadow-[0_1px_0_var(--ring)] has-[[data-slot=input-group-control]:focus-visible]:ring-0 md:w-56 *:first:pl-0">
          <InputGroup.Addon><SearchIcon /></InputGroup.Addon>
          <InputGroup.Input type="search" aria-label="Search" placeholder="Search…" bind:value={search} oninput={() => (page = 0)} />
        </InputGroup.Root>
        <div class="flex flex-wrap gap-x-1 max-md:-mx-2.5">
          {#each counts as { state, count } (state)}
            <ArcaneButton
              action="base"
              size="sm"
              tone="ghost"
              class={["px-2.5 font-normal", selected === state ? "bg-accent" : "text-muted-foreground!"]}
              aria-pressed={selected === state}
              onclick={() => { selected = selected === state ? undefined : state; page = 0; }}
            >
              <span class={["size-1.5 rounded-full", states[state].dot]}></span>
              {states[state].label}
              <span class="tabular-nums">{count}</span>
            </ArcaneButton>
          {/each}
        </div>
        <div class="ml-auto flex items-center">
          <ArcaneButton action="sync" tone="ghost" customLabel="Sync now" loading={busy} onclick={sync} />
          <ArcaneButton action="base" tone="ghost" size="icon" icon={SettingsIcon} aria-label="Settings" onclick={configure} />
        </div>
      </div>
      <div class="overflow-x-auto">
        <Table.Root>
          <Table.Header>
            <Table.Row class="border-b! *:h-9 *:rounded-none! *:bg-transparent *:first:pl-0 *:last:pr-0">
              <Table.Head>Name</Table.Head>
              <Table.Head>Status</Table.Head>
              {#if environments.length > 1}<Table.Head class="max-md:hidden">Environment</Table.Head>{/if}
              <Table.Head class="max-md:hidden">IP address</Table.Head>
              {#if reverse}<Table.Head class="max-md:hidden">Reverse DNS</Table.Head>{/if}
            </Table.Row>
          </Table.Header>
          <Table.Body>
            {#each rows as item (`${item.environment.id}/${item.container}/${item.name}`)}
              <Table.Row variant="static" class="*:py-2.5 *:first:pl-0 *:last:pr-0">
                <Table.Cell class="font-medium max-md:whitespace-normal max-md:wrap-anywhere" title={item.container}>
                  {item.label}<span class="font-normal text-muted-foreground">{item.zone}</span>
                </Table.Cell>
                <Table.Cell>{@render result(item.state, item.detail)}</Table.Cell>
                {#if environments.length > 1}<Table.Cell class="text-muted-foreground max-md:hidden">{item.environment.name}</Table.Cell>{/if}
                <Table.Cell class="max-md:hidden">
                  {#each item.addresses as address (address)}<div class="h-5 font-mono leading-5">{address}</div>{:else}—{/each}
                </Table.Cell>
                {#if reverse}
                  <Table.Cell class="max-md:hidden">
                    {#each item.addresses as address (address)}
                      {const pointer = $derived(item.pointers.find(({ addresses }) => addresses[0] === address))}
                      <div class="h-5 leading-5">{#if pointer}{@render result(pointer.state, pointer.detail)}{:else}—{/if}</div>
                    {:else}—{/each}
                  </Table.Cell>
                {/if}
              </Table.Row>
            {:else}
              <Table.Row variant="static">
                <Table.Cell colspan={5} class="h-32 text-center text-muted-foreground">No records</Table.Cell>
              </Table.Row>
            {/each}
          </Table.Body>
        </Table.Root>
      </div>
      {#if matches.length > pageSize}
        <nav class="flex items-center justify-end gap-1 text-muted-foreground" aria-label="Pagination">
          <span class="px-1 whitespace-nowrap tabular-nums">{current * pageSize + 1}–{current * pageSize + rows.length} of {matches.length}</span>
          <ArcaneButton action="base" tone="ghost" size="icon" icon={ArrowLeftIcon} aria-label="Previous page" disabled={!current} onclick={() => (page = current - 1)} />
          <ArcaneButton action="base" tone="ghost" size="icon" icon={ArrowRightIcon} aria-label="Next page" disabled={(current + 1) * pageSize >= matches.length} onclick={() => (page = current + 1)} />
        </nav>
      {/if}
    {/if}
  </main>
</Tooltip.Provider>
