import { Redirect, useLocalSearchParams } from 'expo-router';
import { ProjectView } from '../../../src/presentation/components/ProjectView.tsx';
import { useConnectionConfig } from '../../../src/presentation/hooks/use-connection-config.ts';

// A chat project. The name comes from the drawer row so the header does not wait for a fetch.
export default function ProjectScreen() {
  const { id, name } = useLocalSearchParams<{ id: string; name?: string }>();
  const { config } = useConnectionConfig();
  if (config === null) return <Redirect href="/pairing" />;
  if (!config) return null;
  return <ProjectView key={id} config={config} projectId={Number(id)} title={name || 'Proje'} />;
}
