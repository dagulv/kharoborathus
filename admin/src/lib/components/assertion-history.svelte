<script lang="ts">
	import { fmtDateTime } from '$lib/format.js';
	import type { AssertionHistory, EdgeEndpoint } from '$lib/types.js';
	let { history, link = false }: { history: AssertionHistory[]; link?: boolean } = $props();
</script>

{#snippet endpoint(entity: EdgeEndpoint)}
	{#if entity.key}<a class="underline" href="/entities/{encodeURIComponent(entity.key)}"
			>{entity.name}</a
		>
	{:else}Retired entity {entity.id}{/if}
{/snippet}
{#each history as item (item.assertionId)}
	<article id={item.assertionId} class="space-y-1 border-b py-4 text-sm target:bg-muted">
		<div>
			{@render endpoint(item.from)} · <strong>{item.type}</strong> · {@render endpoint(item.to)}
			{#if item.qualifier}
				({item.qualifier}){/if}
			{#if link && item.edgeId}<a
					class="ml-2 underline"
					href="/edges/{item.edgeId}#{item.assertionId}">Full history →</a
				>{/if}
		</div>
		<div>
			{item.statement} · {item.trusted ? 'Trusted' : 'Untrusted'} source {item.sourceId}
			· <a class="underline" href="/posts/{item.postId}">Post · revision {item.revision}</a> · {fmtDateTime(
				item.at
			)}
		</div>
		{#if !item.edgeId}<strong>Unresolved</strong>{/if}
		{#if item.supersededAt}
			<div class="text-destructive">Retired {fmtDateTime(item.supersededAt)} · {item.reason}</div>
		{/if}
		<blockquote class="border-l pl-3">
			{item.supersededAt ? 'Historical quote' : 'Quote'} from revision {item.revision} · “{item.quote}”
		</blockquote>
		{#if item.validFrom || item.validTo}<div>
				Valid {item.validFrom ?? 'unknown'} – {item.validTo ?? 'open'}
			</div>{/if}
		{#each Object.entries(item.props) as [key, value]}<div>
				{key} <strong>{value}</strong>
			</div>{/each}
		<small class="text-muted-foreground"
			>Recorded {fmtDateTime(item.recordedAt)} · {item.assertionId}</small
		>
	</article>
{/each}
