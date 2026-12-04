import { redirect } from "next/navigation";
import { getCurrentUser } from "@/lib/auth";
import { getModelKeySummary } from "@/lib/ai/model-keys";
import { ModelKeyForm } from "./model-key-form";

export const dynamic = "force-dynamic";

export const metadata = {
  title: "AI model",
};

export default async function AiModelPage() {
  const user = await getCurrentUser();
  if (!user) redirect("/sign-in");

  const saved = await getModelKeySummary(user.id);

  return (
    <div className="h-full overflow-y-auto bg-canvas">
      <main className="mx-auto w-full max-w-2xl px-4 py-8 sm:px-6">
        <div className="mb-8">
          <p className="text-[11px] font-medium tracking-[0.16em] text-brand uppercase">
            Bring your own key
          </p>
          <h1 className="mt-2 text-3xl font-semibold tracking-[-0.03em]">AI model</h1>
          <p className="mt-2 max-w-md text-sm leading-relaxed text-muted-foreground">
            Workflows are designed and run on your own AI provider account. Paste a key
            from any provider; it is encrypted and never shown again.
          </p>
        </div>

        <ModelKeyForm saved={saved} />
      </main>
    </div>
  );
}
