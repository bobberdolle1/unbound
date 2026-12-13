import React from 'react';
import { PrivilegesModal } from './PrivilegesModal';
import { DiagnosticsModal } from './DiagnosticsModal';
import { DiscordConfirmModal } from './DiscordConfirmModal';
import { LuaEditorModal } from './LuaEditorModal';
import { StrategyLabModal } from './StrategyLabModal';
import { AutoTuneVNextModal } from './AutoTuneVNextModal';
import { engine } from '../../../wailsjs/go/models';

interface ModalHostProps {
  // Privilege Overlay
  privilegeError: string;
  platform: string;
  onClosePrivilegeModal: () => void;

  // Diagnostics Modal
  isDiagOpen: boolean;
  isDiagRunning: boolean;
  diagResults: engine.DiagnosticResult[];
  doctorResult?: engine.DoctorResult | null;
  onRunMode?: (mode: string) => void;
  onCloseDiagnosticsModal: () => void;

  // Discord Clean Modal
  isDiscordCleanModalOpen?: boolean;
  discordRunningProcs?: string[];
  onCancelDiscordClean?: () => void;
  onConfirmDiscordClean?: () => void;

  // Strategy Lab Modal
  isStrategyLabOpen?: boolean;
  onCloseStrategyLab?: () => void;
  onSaveDiscoveredProfileSuccess?: (name: string) => void;

  // AutoTune vNext Modal
  isAutoTuneVNextOpen?: boolean;
  onCloseAutoTuneVNext?: () => void;
  onLegacyAutoTune?: () => void;
  onAutoTuneVNextRunningChange?: (running: boolean) => void;

  // LUA Editor Modal
  isLuaOpen: boolean;
  onCloseLuaModal: () => void;
  onLuaSaved: () => void;
}

export const ModalHost: React.FC<ModalHostProps> = (props) => {
  return (
    <>
      <PrivilegesModal
        privilegeError={props.privilegeError}
        platform={props.platform}
        onClose={props.onClosePrivilegeModal}
      />

      <DiagnosticsModal
        isOpen={props.isDiagOpen}
        isRunning={props.isDiagRunning}
        results={props.diagResults}
        doctorResult={props.doctorResult}
        onRunMode={props.onRunMode}
        onClose={props.onCloseDiagnosticsModal}
      />

      {props.isLuaOpen && <LuaEditorModal onClose={props.onCloseLuaModal} onSaved={props.onLuaSaved} />}

      <DiscordConfirmModal
        isOpen={Boolean(props.isDiscordCleanModalOpen)}
        runningProcesses={props.discordRunningProcs || []}
        onCancel={props.onCancelDiscordClean || (() => {})}
        onConfirm={props.onConfirmDiscordClean || (() => {})}
      />

      <StrategyLabModal
        isOpen={Boolean(props.isStrategyLabOpen)}
        onClose={props.onCloseStrategyLab || (() => {})}
        onSaveProfileSuccess={props.onSaveDiscoveredProfileSuccess}
      />

      <AutoTuneVNextModal
        isOpen={Boolean(props.isAutoTuneVNextOpen)}
        onClose={props.onCloseAutoTuneVNext || (() => {})}
        onLegacyAutoTune={props.onLegacyAutoTune}
        onRunningChange={props.onAutoTuneVNextRunningChange || (() => {})}
        platform={props.platform}
      />
    </>
  );
};
