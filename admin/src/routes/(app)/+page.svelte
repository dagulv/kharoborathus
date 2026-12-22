<script lang="ts">
	import { invalidateAll } from '$app/navigation';
	import { api, actionError } from '$lib/api.js';
	import { Button } from '$lib/components/ui/button/index.js';
	import { toast } from 'svelte-sonner';
	import { onMount } from 'svelte';
	import * as Card from '$lib/components/ui/card/index.js';
	import type { PageProps } from './$types';

	let saving = $state(false);
	onMount(() => {
		const timer = setInterval(() => {
			if (!document.hidden && !saving) void invalidateAll();
		}, 30000);
		return () => clearInterval(timer);
	});
	async function update(path: string, body: unknown) {
		saving = true;
		try {
			await api('/admin/' + path, { method: 'PUT', body });
			await invalidateAll();
			toast.success('Settings saved');
		} catch (e) {
			toast.error(actionError(e, 'Could not save settings'));
		} finally {
			saving = false;
		}
	}
	function age(seconds: number) {
		if (seconds < 60) return '<1m';
		if (seconds < 3600) return Math.floor(seconds / 60) + 'm';
		return Math.floor(seconds / 3600) + 'h ' + Math.floor((seconds % 3600) / 60) + 'm';
	}
	const storage = (bytes: number) =>
		(bytes / 1048576).toLocaleString(undefined, { maximumFractionDigits: 1 }) + ' MiB';
	const currency = new Intl.NumberFormat('en-US', {
		style: 'currency',
		currency: 'USD',
		maximumFractionDigits: 6
	});
	const usd = (micros: number) => currency.format(micros / 1_000_000);
	const stages = [
		['pending', 'Fetch'],
		['extracted', 'Quality'],
		['accepted', 'Enrichment']
	];

	let { data }: PageProps = $props();

	const stats = $derived(data.stats);
	const budget = $derived(stats.providers.reduce((sum, p) => sum + p.budgetMicros, 0));
	const spent = $derived(stats.providers.reduce((sum, p) => sum + p.estimatedMicros, 0));

	const LINK_STATUSES = ['pending', 'accepted', 'rejected', 'duplicate', 'failed'];

	// Mirrors dailySearchBudget in internal/adapter/search/search.go
	const SEARCH_BUDGET = 322;
</script>

<svelte:head><title>Admin</title></svelte:head>

{#snippet stat(label: string, value: string | number)}
	<Card.Root class="gap-1 py-3">
		<Card.Content class="px-4">
			<div class="text-xs text-muted-foreground">{label}</div>
			<div class="text-xl font-semibold tabular-nums">{value}</div>
		</Card.Content>
	</Card.Root>
{/snippet}

<div class="mb-5 flex items-center justify-between gap-3">
	<div>
		<h1 class="text-lg font-semibold">Ingestion {stats.paused ? 'paused' : 'running'}</h1>
		<p class="text-xs text-muted-foreground">
			Refreshes every 30 seconds · Worker changes take a few seconds
		</p>
	</div>
	<Button
		variant={stats.paused ? 'default' : 'destructive'}
		disabled={saving}
		onclick={() => {
			if (
				!stats.paused ||
				confirm(
					'Start all enabled sources, queued backfills and discovery with the saved daily limits?'
				)
			)
				void update('ingestion', { paused: !stats.paused });
		}}>{stats.paused ? 'Resume ingestion' : 'Pause ingestion'}</Button
	>
</div>
<div class="mb-4 grid grid-cols-2 gap-3 sm:grid-cols-5">
	{@render stat('Published · 1h', stats.postsHour)}
	{@render stat('Failed revisions · 24h', stats.failed)}
	{@render stat('Discovery jobs', stats.discoveryQueue)}
	{@render stat('Database', storage(stats.bytes))}
	{@render stat(
		'Growth · 24h',
		stats.previousBytes === null ? 'Collecting' : storage(stats.bytes - stats.previousBytes)
	)}
</div>
<div class="mb-6 rounded-xl border p-4">
	<table>
		<thead
			><tr><th>Article queue</th><th>In progress</th><th>Retrying</th><th>Oldest revision</th></tr
			></thead
		>
		<tbody
			>{#each stages as [key, label] (key)}
				{@const q = stats.queues[key]}
				<tr
					><td>{label}</td><td>{q?.count ?? 0}</td><td>{q?.retrying ?? 0}</td><td
						>{q ? age(q.age) : '—'}</td
					></tr
				>
			{/each}</tbody
		>
	</table>
	<p class="mt-3 text-xs text-muted-foreground">
		{stats.backfills} backfills queued · {stats.backfillErrors} delayed by errors
	</p>
</div>
<h2 class="text-sm font-medium">Activity · last 24 hours</h2>
<p class="mt-1 mb-3 text-xs text-muted-foreground">
	Stages include work on earlier arrivals and resyncs.
</p>
<div class="mb-6 grid grid-cols-2 gap-3 sm:grid-cols-5">
	{@render stat('New URLs', stats.newArticles)}
	{@render stat('Fetched', stats.fetched)}
	{@render stat('Extracted', stats.extracted)}
	{@render stat('Accepted', stats.accepted)}
	{@render stat('Published', stats.postsToday)}
</div>
<h2 class="text-sm font-medium">Daily provider limits</h2>
<p class="mt-2 text-sm tabular-nums">
	{usd(spent)} estimated of {usd(budget)} total
	{#if stats.postsUTC}
		· {usd(spent / stats.postsUTC)} per new publication{/if}
</p>
<p class="mt-1 mb-3 text-xs text-muted-foreground">
	Usage resets at 00:00 UTC. Changes apply to the next request and keep today's usage. Retries count
	and estimates include pending reservations. Set either limit to zero to stop new calls.
</p>
<div class="mb-6 grid gap-3 lg:grid-cols-3">
	{#each stats.providers as p (p.name)}
		{@const editable = p.name === 'jev' || p.name === 'deepseek'}
		{@const callsBlocked = p.used >= p.limit}
		{@const budgetBlocked = p.estimatedMicros + p.reservationMicros > p.budgetMicros}
		{@const disabled = p.limit === 0 || p.budgetMicros === 0}
		{#key p.limit + '-' + p.budgetMicros}
			<form
				class="flex flex-col gap-3 rounded-xl border p-4 text-sm"
				onsubmit={(e) => {
					e.preventDefault();
					if (!editable || saving) return;
					const form = new FormData(e.currentTarget);
					const limit = Number(form.get('limit'));
					const budgetMicros = Math.round(Number(form.get('budget')) * 1_000_000);
					void update('limits/' + p.name, { limit, budgetMicros });
				}}
			>
				<div class="flex flex-wrap items-center justify-between gap-1">
					<strong>{p.name === 'deepseek' ? 'DeepSeek' : p.name === 'jev' ? 'Jev' : 'Brave'}</strong>
					{#if disabled}<span class="text-xs text-muted-foreground">Disabled</span>
					{:else if callsBlocked || budgetBlocked}
						<span class="text-xs font-medium text-destructive"
							>{callsBlocked && budgetBlocked
								? 'Both limits reached'
								: callsBlocked
									? 'Call limit reached'
									: 'Insufficient budget'}</span
						>
					{/if}
				</div>
				<div class="space-y-1 text-xs text-muted-foreground tabular-nums">
					<div class="flex justify-between">
						<span>Calls today</span><span
							>{p.used.toLocaleString()} / {p.limit.toLocaleString()}</span
						>
					</div>
					<div class="flex justify-between">
						<span>Estimated spend</span><span>{usd(p.estimatedMicros)} / {usd(p.budgetMicros)}</span
						>
					</div>
					<div class="flex justify-between"><span>Errors</span><span>{p.errors}</span></div>
				</div>
				{#if editable}
					<div class="grid grid-cols-2 gap-3">
						<label
							>Calls per day<input
								required
								type="number"
								min="0"
								max="10000000"
								step="1"
								name="limit"
								value={p.limit}
								disabled={saving}
							/></label
						>
						<label
							>Budget (USD/day)<input
								required
								type="number"
								min="0"
								max="2147.483647"
								step="0.000001"
								name="budget"
								value={p.budgetMicros / 1_000_000}
								disabled={saving}
							/></label
						>
					</div>
					<div class="text-xs text-muted-foreground">
						Each call reserves {usd(p.reservationMicros)} until usage is known.
					</div>
					<Button type="submit" class="mt-auto" variant="outline" size="sm" disabled={saving}
						>Save limits</Button
					>
				{:else}
					<p class="text-xs text-muted-foreground">Search is disabled during testing.</p>
				{/if}
			</form>
		{/key}
	{/each}
</div>
{#if stats.rates?.length}
	<h2 class="mb-2 text-sm font-medium">Busiest sources · settled revisions in 24h</h2>
	<div class="mb-6 overflow-x-auto rounded-xl border px-4">
		<table>
			<thead
				><tr><th>Source</th><th>Decisions</th><th>Accepted</th><th>Duplicate</th><th>Failed</th></tr
				></thead
			>
			<tbody
				>{#each stats.rates as rate (rate.url)}
					<tr
						><td class="max-w-72 truncate" title={rate.url}>{rate.url}</td><td>{rate.total}</td><td
							>{Math.round((100 * rate.accepted) / rate.total)}%</td
						><td>{Math.round((100 * rate.duplicates) / rate.total)}%</td><td>{rate.failed}</td></tr
					>
				{/each}</tbody
			>
		</table>
	</div>
{/if}
<h2 class="mb-2 text-sm font-medium">Overview</h2>

<div class="grid grid-cols-2 gap-3 sm:grid-cols-5">
	{@render stat('Sources', stats.sources)}
	{@render stat('Enabled sources', stats.enabledSources)}
	{@render stat('Flagged sources', stats.flaggedSources)}
	{@render stat('Posts', stats.posts)}
	{@render stat('Published today · UTC', stats.postsUTC)}
</div>

<h2 class="mt-8 mb-2 text-sm font-medium">Discovered links</h2>

<div class="grid grid-cols-2 gap-3 sm:grid-cols-5">
	{#each LINK_STATUSES as status (status)}
		{@render stat(status[0].toUpperCase() + status.slice(1), stats.links[status] ?? 0)}
	{/each}
</div>

<h2 class="mt-8 mb-2 text-sm font-medium">Search discovery</h2>

<div class="grid grid-cols-2 gap-3 sm:grid-cols-5">
	{@render stat('Brave searches (24h)', `${stats.searchesToday} / ${SEARCH_BUDGET}`)}
</div>

<div class="mt-6 flex gap-4 text-sm">
	<a class="text-primary hover:underline" href="/sources">Browse sources →</a>
	<a class="text-primary hover:underline" href="/posts">Browse posts →</a>
</div>

<style>
	table {
		width: 100%;
		font-size: 0.875rem;
		font-variant-numeric: tabular-nums;
	}
	th,
	td {
		padding: 0.6rem 0.4rem;
		text-align: right;
		white-space: nowrap;
	}
	th:first-child,
	td:first-child {
		text-align: left;
	}
	th,
	label {
		color: var(--muted-foreground);
		font-size: 0.75rem;
		font-weight: 500;
	}
	tr + tr,
	tbody {
		border-top: 1px solid var(--border);
	}
	input {
		display: block;
		width: 100%;
		margin-top: 0.3rem;
		padding: 0.45rem;
		border: 1px solid var(--border);
		border-radius: 0.4rem;
		color: var(--foreground);
	}
</style>
