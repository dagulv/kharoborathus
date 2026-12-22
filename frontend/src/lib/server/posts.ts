import { error } from '@sveltejs/kit';
import { API_URL } from '$app/env/private';
import type { FeedPost } from '#lib/types.js';

export const FEED_PAGE_SIZE = 30;

type APIPost = Omit<FeedPost, 'postedAt'> & { postedAt: string | null; createdAt: string };

type Category = { key: string; terms: Record<string, string> };

export function selectedCategories(url: URL) {
	const selected = [...new Set(url.searchParams.getAll('category').filter(Boolean))];
	if (selected.length > 10) error(400, 'Choose at most 10 categories');
	return selected;
}

export async function listCategories() {
	const res = await fetch(`${API_URL}/categories`);
	if (!res.ok) throw new Error(`Categories API answered ${res.status}`);
	const categories: Category[] = await res.json();
	return categories
		.map(({ key, terms }) => {
			const label = terms.en || terms.sv || key.replaceAll('_', ' ');
			return { key, label: label.charAt(0).toUpperCase() + label.slice(1) };
		})
		.sort((a, b) => a.label.localeCompare(b.label, 'en'));
}

export async function listPosts(categories: string[], after?: string) {
	const params = new URLSearchParams({ limit: String(FEED_PAGE_SIZE) });
	if (after) params.set('after', after);
	for (const category of categories) params.append('category', category);

	const res = await fetch(`${API_URL}/posts?${params}`).catch(() => {
		error(502, 'Go app unreachable');
	});

	// The API answers 400 for a cursor that names no post.
	if (res.status === 400) error(400, (await res.text()).trim());
	if (!res.ok) error(502, `Posts API answered ${res.status}`);

	const posts: APIPost[] = await res.json();

	return posts.map((p): FeedPost => ({
		id: p.id,
		domainUrl: p.domainUrl,
		url: p.url,
		title: p.title,
		shortContent: p.shortContent,
		postedAt: p.postedAt ?? p.createdAt
	}));
}
