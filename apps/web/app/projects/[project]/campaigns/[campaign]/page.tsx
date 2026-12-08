"use client";
import { use } from "react";
import { CampaignView } from "@/components/CampaignView";

export default function CampaignPage({ params }: { params: Promise<{ project: string; campaign: string }> }) {
  const { project, campaign } = use(params);
  return <CampaignView project={project} campaign={campaign} />;
}
