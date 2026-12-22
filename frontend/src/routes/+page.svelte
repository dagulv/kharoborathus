<script lang="ts">
	import Feed from '#lib/feed.svelte';
	import type { PageProps } from './$types';
	let { data }: PageProps = $props();
	let draft = $derived([...data.selected]);
</script>

<svelte:head><title>Kharoborathus</title></svelte:head>

<main class="mx-auto max-w-2xl px-4 py-6">
	<h1 class="mb-4 text-xl font-semibold">Kharoborathus</h1>
	{#key JSON.stringify(data.selected)}
		{#if data.categories?.length}
			<details class="mb-3 rounded-xl border border-zinc-200">
				<summary class="cursor-pointer rounded-xl px-4 py-3 text-sm font-medium">
					Categories <span class="ml-1 font-normal text-zinc-500"
						>{data.selected.length ? data.selected.length + ' selected' : 'All'}</span
					>
				</summary>
				<form method="GET" action="/" class="border-t border-zinc-100 p-4">
					<fieldset>
						<legend class="mb-3 text-xs text-zinc-600"
							>Choose up to 10. Posts must match every selected category.</legend
						>
						<div class="grid gap-x-4 gap-y-1 sm:grid-cols-2">
							{#each data.categories as category (category.key)}
								<label
									class="flex cursor-pointer items-center gap-2 rounded-md p-1.5 text-sm hover:bg-zinc-50 has-disabled:cursor-not-allowed has-disabled:opacity-50"
								>
									<input
										class="size-4 accent-zinc-900"
										type="checkbox"
										name="category"
										value={category.key}
										bind:group={draft}
										disabled={draft.length >= 10 && !draft.includes(category.key)}
									/>
									{category.label}
								</label>
							{/each}
						</div>
					</fieldset>
					<div class="mt-4 flex items-center gap-4">
						<button
							class="cursor-pointer rounded-lg bg-zinc-900 px-4 py-2 text-sm font-medium text-white hover:bg-zinc-700"
							type="submit">Apply filters</button
						>
						<button
							type="button"
							class="cursor-pointer text-sm text-zinc-600 underline"
							onclick={() => (draft = [])}>Deselect all</button
						>
					</div>
				</form>
			</details>
		{:else if !data.categories}
			<p class="mb-3 text-sm text-zinc-500">Categories are temporarily unavailable.</p>
		{/if}
		{#if data.selected.length}
			<div class="mb-3 flex flex-wrap items-center gap-2">
				{#each data.selected as key (key)}
					{@const label = data.categories?.find((c) => c.key === key)?.label ?? key}
					{@const params = new URLSearchParams(
						data.selected.filter((k) => k !== key).map((k) => ['category', k])
					)}
					<a
						class="rounded-full bg-zinc-100 px-3 py-1 text-sm hover:bg-zinc-200"
						aria-label={'Remove ' + label}
						href={params.size ? '/?' + params : '/'}>{label} ×</a
					>
				{/each}
				<a class="text-sm text-zinc-600 underline" href="/">Clear all</a>
			</div>
		{/if}
		<Feed initial={data.posts} selected={data.selected} />
	{/key}
</main>
