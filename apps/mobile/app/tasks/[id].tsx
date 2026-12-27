import { useLocalSearchParams, useRouter } from 'expo-router';
import { StyleSheet, Text } from 'react-native';
import { colors, typography } from '../../src/presentation/theme.ts';
import { font } from '../../src/presentation/font.ts';
import { Screen } from '../../src/presentation/components/Screen.tsx';
import { TaskDetail } from '../../src/presentation/components/TaskDetail.tsx';
import { useConnectionConfig } from '../../src/presentation/hooks/use-connection-config.ts';
import { useTaskDetail } from '../../src/presentation/hooks/use-task-detail.ts';

export default function TaskDetailRoute() {
  const router = useRouter();
  const { id, agentName } = useLocalSearchParams<{ id: string; agentName?: string }>();
  const taskId = Number(id);
  const { config } = useConnectionConfig();
  const detail = useTaskDetail(config ?? null, taskId);

  if (Number.isNaN(taskId)) {
    return <Screen><Text style={styles.error}>Geçersiz görev</Text></Screen>;
  }

  return <Screen>
    <TaskDetail
      task={detail.task}
      loading={detail.loading}
      error={detail.error}
      agentName={agentName}
      onBack={() => router.back()}
      onRefresh={() => void detail.refresh()}
      onReview={detail.review}
      reviewBusy={detail.reviewBusy}
      reviewError={detail.reviewError}
    />
  </Screen>;
}

const styles = StyleSheet.create({
  error: { color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
});
