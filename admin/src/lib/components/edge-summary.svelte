<script lang="ts">
	import { fmtDateTime } from '$lib/format.js';
	import type { EdgeSummary } from '$lib/types.js';
	let { edge, preview = false }: { edge: EdgeSummary; preview?: boolean } = $props();
</script>

<div class="space-y-1 text-sm">
	<div>
		{#if edge.disputed}<strong class="text-destructive">Disputed · </strong>{/if}
		{edge.postCount} posts · {fmtDateTime(edge.firstAt)} – {fmtDateTime(edge.latestAt)}
	</div>
	{#if edge.validFrom || edge.validTo}
		<div>Valid {edge.validFrom ?? 'unknown'} – {edge.validTo ?? 'open'}</div>
	{/if}
	{#each Object.entries(edge.props) as [key, value]}
		<div>{key} <strong>{value}</strong></div>
	{/each}
	{#each Object.entries(edge.support) as [key, id]}
		<a class="block underline" href="/edges/{edge.id}#{id}">{key} · supporting assertion {id}</a>
	{/each}
	{#if preview}
		{#each edge.evidence as item}
			<blockquote class="border-l pl-3">
				<a class="underline" href="/posts/{item.postId}"
					>{fmtDateTime(item.at)} · revision {item.revision}</a
				>
				· {item.statement} · “{item.quote}”
			</blockquote>
		{/each}
	{/if}
</div>
