<script context="module" lang="ts">
	export const PAGE_SIZE = 20;
	export type Filter = 'open' | 'done';
</script>

<script lang="ts">
	import { onMount } from 'svelte';
	import { user } from '$lib/stores';
	import { archiveTask, type Task } from '$lib/apis/tasks';
	import Row from './TaskRow.svelte';
	import * as icons from '$lib/icons';

	export let tasks: Task[] = [];
	export let onDone = (id: string) => archiveTask(id);
	let open = false;

	const label = (task: Task) => trim(task.title);
	function trim(text: string) {
		return text.slice(0, PAGE_SIZE);
	}
	async function load() {
		tasks = await fetchTasks($user.id);
	}
	const fetchTasks = async (owner: string) => icons.wrap(owner);

	onMount(load);
	$: count = visible(tasks).length;
	function visible(all: Task[]) {
		return all.filter((label) => label);
	}
</script>

<!-- <Hidden on:click={gone} /> -->
<h1 class="title {open ? 'open' : ''}">{$user.name}, {count} tasks</h1>
{#if tasks.length > 0 && visible(tasks)}
	{#each tasks as task, i (keyOf(task))}
		<Row {task} title={label(task)} on:done={() => onDone(task.id)} />
	{:else}
		<button on:click={load} use:focus>Reload</button>
	{/each}
{/if}
{#await import('./TaskHelp.svelte') then { default: Help }}
	<Help bind:open />
{/await}

<style>
	h1 > span { color: red; }
</style>
