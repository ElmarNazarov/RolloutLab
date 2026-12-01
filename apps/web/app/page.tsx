"use client";
import Link from "next/link";
import { useEffect, useState } from "react";
import { useT } from "@/components/I18n";
import { api, ApiError } from "@/lib/client";

interface Project { id: string; name: string; registryPath: string }

export default function Home() {
  const { t } = useT();
  const [items, setItems] = useState<Project[] | null>(null);
  const [err, setErr] = useState("");
  useEffect(() => {
    api<{ items: Project[] }>("/projects").then((p) => setItems(p.items), (e: ApiError) => setErr(`${e.code}: ${e.detail}`));
  }, []);
  return (
    <>
      <h1>{t("projects")}</h1>
      {err && <p role="alert" className="error">{err}</p>}
      {!items && !err && <p aria-busy="true">{t("loading")}</p>}
      {items?.length === 0 && <p>{t("noProjects")}</p>}
      <ul>
        {items?.map((p) => (
          <li key={p.id}>
            <Link href={`/projects/${encodeURIComponent(p.id)}`}>{p.name || p.id}</Link> <code className="digest">{p.id}</code>
          </li>
        ))}
      </ul>
      <p>
        <button type="button" onClick={async () => { await fetch("/api/session", { method: "DELETE" }); window.location.href = "/login"; }}>
          {t("signOut")}
        </button>
      </p>
    </>
  );
}
