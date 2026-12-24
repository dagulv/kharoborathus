<script lang="ts">
	import AssertionHistory from '$lib/components/assertion-history.svelte';
	import EdgeSummary from '$lib/components/edge-summary.svelte';
	import type { PageProps } from './$types';
	let { data }: PageProps = $props();
	const edge = $derived(data.edge.current);
</script>

<svelte:head><title>Edge history · Admin</title></svelte:head>
{#if edge}
	<h1 class="mb-3 text-lg font-semibold">
		<a class="underline" href="/entities/{encodeURIComponent(edge.from.key)}">{edge.from.name}</a>
		{edge.type}
		<a class="underline" href="/entities/{encodeURIComponent(edge.to.key)}">{edge.to.name}</a>
	</h1>
	<EdgeSummary {edge} />
{:else}
	<h1 class="text-lg font-semibold">Withdrawn edge</h1>
{/if}
<h2 class="mt-6 font-semibold">Assertion history</h2>
<AssertionHistory history={data.edge.history} />
