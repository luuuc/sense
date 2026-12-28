<script lang="ts">
export const pageSize = 20;
</script>

<script setup lang="ts">
import { computed, onMounted } from 'vue';
import TaskRow from './TaskRow.vue';
import { fetchTasks, formatDate, isLate } from '@/lib/tasks';

const props = defineProps<{ list: string }>();
const title = computed(() => formatDate(props.list));

async function load() {
	await fetchTasks(props.list);
}

function remove(id: string) {
	load();
}

onMounted(load);
</script>

<template>
	<section :class="{ late: isLate(tasks) }">
		<h2>{{ title }}</h2>
		<task-row
			v-for="task in tasks"
			:key="task.id"
			:task="task"
			@remove="remove(task.id)"
			@refresh="load"
		/>
		<EmptyState v-if="!tasks.length" />
	</section>
</template>

<style scoped>
section { color: red; }
</style>
