package reporting

import "testing"

func BuildStudioV2RunForTest(t *testing.T, root, runID string, seal bool, modelName, bndPath string, bnd map[string]any, answers map[string]string) string {
	t.Helper()
	return buildStudioV2Run(t, root, runID, seal, modelName, bndPath, bnd, answers)
}

func WriteCanonicalFileForTest(t *testing.T, path string, value any) []byte {
	t.Helper()
	return writeCanonicalFile(t, path, value)
}
